package sandbox

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// A partition is only constructed for a direct invocation, never deserialized
// from an extension or applied as an exception to a session's inherited rules.
type partitionView struct {
	root, leaf string
	listenPort int
	brokerPort int
}

// WrapPartitionedExec exposes a single existing data partition and private
// scratch for writing. No runtime, shared workspace or installer grants.
func WrapPartitionedExec(mode NetworkMode, listenPort int, scratch, root, leaf, bin string, args []string) (string, []string, error) {
	return wrapPartitionedExec(mode, listenPort, 0, scratch, root, leaf, bin, args)
}

// WrapBrokeredExec adds only the caller's private, authenticated loopback
// broker. Never fall back to the host network on unsupported backends.
func WrapBrokeredExec(mode NetworkMode, listenPort int, broker *net.TCPListener, scratch, root, leaf, bin string, args []string) (string, []string, error) {
	if runtime.GOOS != "darwin" || broker == nil || (mode != NetworkDeny && mode != NetworkLocal) {
		return "", nil, errors.New("isolated broker unavailable")
	}
	addr, ok := broker.Addr().(*net.TCPAddr)
	if !ok || addr.IP.String() != "127.0.0.1" || addr.Port <= 0 || addr.Port == listenPort {
		return "", nil, errors.New("invalid partition broker")
	}
	return wrapPartitionedExec(mode, listenPort, addr.Port, scratch, root, leaf, bin, args)
}

func wrapPartitionedExec(mode NetworkMode, listenPort, brokerPort int, scratch, root, leaf, bin string, args []string) (string, []string, error) {
	if listenPort < 0 || listenPort > 65535 {
		return "", nil, errors.New("invalid partition listener port")
	}
	p, err := partitionProfile(mode, scratch, root, leaf)
	if err != nil {
		return "", nil, err
	}
	p.partition.listenPort = listenPort
	p.partition.brokerPort = brokerPort
	return WrapExec(p, bin, args)
}

func partitionProfile(mode NetworkMode, scratch, root, leaf string) (Profile, error) {
	p, err := InstallerProfile(NetworkDeny, scratch)
	if err != nil {
		return Profile{}, err
	}
	switch mode {
	case NetworkLocal:
		p.Network.Mode = mode
		if runtime.GOOS != "linux" {
			tcpInUse, udpInUse, err := ListeningLocalPorts()
			if err != nil {
				return Profile{}, fmt.Errorf("%w: %v", errNoPortSnapshot, err)
			}
			p.Network.DenyLoopbackTCP = tcpInUse
			p.Network.DenyLoopbackUDP = udpInUse
		}
		p.Network.DenyLoopbackPorts = uniquePorts(LocalProxyPorts())
	case NetworkDeny, NetworkAllow:
		p.Network.Mode = mode
	default:
		return Profile{}, errors.New("invalid partition network mode")
	}
	roots, err := validatedWorkRoots()
	if err != nil {
		return Profile{}, err
	}
	for _, dir := range []string{root, leaf} {
		real, err := filepath.EvalSymlinks(dir)
		if err != nil || real != dir || !filepath.IsAbs(dir) || strings.ContainsAny(dir, "\x00\r\n") {
			return Profile{}, errors.New("invalid partition directory")
		}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			return Profile{}, errors.New("missing partition directory")
		}
	}
	if !isStrictSubpath(root, filepath.Dir(leaf)) || isSameOrSubpath(scratch, root) || isSameOrSubpath(root, scratch) {
		return Profile{}, errors.New("invalid partition scope")
	}
	fs := &p.Filesystem
	if root == roots.stores {
		// Replace only this baseline subtree rule with a live partition view.
		// Credentials, name denials and protected state remain in force.
		whole := func(r PathRule) bool { return r.Kind == PathSubtree && r.Path == root }
		fs.DenyRead = slices.DeleteFunc(fs.DenyRead, whole)
		fs.DenyWrite = slices.DeleteFunc(fs.DenyWrite, whole)
	} else {
		// A custom data root must be outside managed state and meet the
		// same minimum validation as an independent writable directory.
		if isSameOrSubpath(roots.hoxiHome, root) || isSameOrSubpath(root, roots.hoxiHome) {
			return Profile{}, errors.New("partition overlaps protected state")
		}
		if _, err := InstallerProfile(NetworkDeny, scratch, root); err != nil {
			return Profile{}, err
		}
	}
	fs.AllowWrite = append(fs.AllowWrite, PathRule{Path: leaf, Kind: PathSubtree})
	fs.DenyExec = append(fs.DenyExec, PathRule{Path: root, Kind: PathSubtree})
	p.partition = &partitionView{root: root, leaf: leaf}
	return p, nil
}
