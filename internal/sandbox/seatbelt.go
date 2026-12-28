package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

const sandboxExec = "/usr/bin/sandbox-exec"

// seatbeltBase is copied from Kilo Code packages/kilo-sandbox/src/seatbelt-base.ts
// so runtime helpers, TTYs and system services keep working under (deny default).
const seatbeltBase = `(version 1)

(deny default)

(allow process-exec)
(allow process-fork)
(allow signal (target same-sandbox))
(allow process-info* (target same-sandbox))

(allow file-write-data
  (require-all
    (path "/dev/null")
    (vnode-type CHARACTER-DEVICE)))

(allow sysctl-read
  (sysctl-name "hw.activecpu")
  (sysctl-name "hw.busfrequency_compat")
  (sysctl-name "hw.byteorder")
  (sysctl-name "hw.cacheconfig")
  (sysctl-name "hw.cachelinesize_compat")
  (sysctl-name "hw.cpufamily")
  (sysctl-name "hw.cpufrequency_compat")
  (sysctl-name "hw.cputype")
  (sysctl-name "hw.l1dcachesize_compat")
  (sysctl-name "hw.l1icachesize_compat")
  (sysctl-name "hw.l2cachesize_compat")
  (sysctl-name "hw.l3cachesize_compat")
  (sysctl-name "hw.logicalcpu_max")
  (sysctl-name "hw.machine")
  (sysctl-name "hw.model")
  (sysctl-name "hw.memsize")
  (sysctl-name "hw.ncpu")
  (sysctl-name "hw.nperflevels")
  (sysctl-name-prefix "hw.optional.arm.")
  (sysctl-name-prefix "hw.optional.armv8_")
  (sysctl-name "hw.packages")
  (sysctl-name "hw.pagesize_compat")
  (sysctl-name "hw.pagesize")
  (sysctl-name "hw.physicalcpu")
  (sysctl-name "hw.physicalcpu_max")
  (sysctl-name "hw.logicalcpu")
  (sysctl-name "hw.cpufrequency")
  (sysctl-name "hw.tbfrequency_compat")
  (sysctl-name "hw.vectorunit")
  (sysctl-name "machdep.cpu.brand_string")
  (sysctl-name "kern.argmax")
  (sysctl-name "kern.hostname")
  (sysctl-name "kern.hv_vmm_present")
  (sysctl-name "kern.maxfilesperproc")
  (sysctl-name "kern.maxproc")
  (sysctl-name "kern.osproductversion")
  (sysctl-name "kern.osrelease")
  (sysctl-name "kern.ostype")
  (sysctl-name "kern.osvariant_status")
  (sysctl-name "kern.osversion")
  (sysctl-name "kern.secure_kernel")
  (sysctl-name "kern.usrstack64")
  (sysctl-name "kern.version")
  (sysctl-name "sysctl.proc_cputype")
  (sysctl-name "vm.loadavg")
  (sysctl-name-prefix "hw.perflevel")
  (sysctl-name-prefix "kern.proc.pgrp.")
  (sysctl-name-prefix "kern.proc.pid.")
  (sysctl-name-prefix "net.routetable.")
)

(allow sysctl-write
  (sysctl-name "kern.grade_cputype"))

(allow iokit-open
  (iokit-registry-entry-class "RootDomainUserClient")
  ; on-device macOS Vision/CoreML/Metal compute without network or filesystem elevation
  (iokit-registry-entry-class "IOSurfaceRootUserClient")
  (iokit-registry-entry-class "AGXDeviceUserClient")
  (iokit-registry-entry-class "H11ANEInDirectPathClient"))

(allow mach-lookup
  (global-name "com.apple.system.opendirectoryd.libinfo"))

(allow ipc-posix-sem)

(allow ipc-posix-shm-read-data
  ipc-posix-shm-write-create
  ipc-posix-shm-write-unlink
  (ipc-posix-name-regex #"^/__KMP_REGISTERED_LIB_[0-9]+$"))

(allow mach-lookup
  (global-name "com.apple.PowerManagement.control"))

(allow pseudo-tty)
(allow file-read* file-write* file-ioctl (literal "/dev/ptmx"))
(allow file-read* file-write*
  (require-all
    (regex #"^/dev/ttys[0-9]+")
    (extension "com.apple.sandbox.pty")))
(allow file-ioctl (regex #"^/dev/ttys[0-9]+"))

(allow ipc-posix-shm-read* (ipc-posix-name-prefix "apple.cfprefs."))
(allow mach-lookup
  (global-name "com.apple.cfprefsd.daemon")
  (global-name "com.apple.cfprefsd.agent")
  (local-name "com.apple.cfprefsd.agent"))
(allow user-preference-read)

; system services required by common command-line runtimes
(allow system-socket (require-all (socket-domain AF_SYSTEM) (socket-protocol 2)))
(allow mach-lookup
  (global-name "com.apple.bsd.dirhelper")
  (global-name "com.apple.system.opendirectoryd.membership")
  (global-name "com.apple.SecurityServer")
  (global-name "com.apple.networkd")
  (global-name "com.apple.ocspd")
  (global-name "com.apple.trustd.agent")
  (global-name "com.apple.SystemConfiguration.DNSConfiguration")
  (global-name "com.apple.SystemConfiguration.configd")
  (global-name "com.apple.aneuserd")
  (global-name "com.apple.appleneuralengine")
  (global-name "com.apple.cvmsServ")
  (xpc-service-name "com.apple.MTLCompilerService")
  (xpc-service-name "com.apple.ANECompilerService"))
(allow sysctl-read (sysctl-name-regex #"^net.routetable"))

; block container manager Mach/XPC services and shared memory to prevent sandbox escape
(deny mach-lookup
  (xpc-service-name-prefix "com.docker.")
  (global-name-prefix "com.docker.")
  (global-name-prefix "dev.kdrag0n.OrbStack"))
(deny ipc-posix-shm*
  (ipc-posix-name-prefix "docker")
  (ipc-posix-name-prefix "com.docker."))
`

// seatbeltAvailable reports whether macOS /usr/bin/sandbox-exec is installed.
func seatbeltAvailable() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	st, err := os.Stat(sandboxExec)
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

var (
	canApplyOnce   sync.Once
	canApplyResult bool
)

// seatbeltCanApply reports whether the current process can actually enter a
// Seatbelt sandbox via /usr/bin/sandbox-exec (returns false when already
// confined inside an outer macOS Seatbelt sandbox that forbids nested sandbox_apply).
func seatbeltCanApply() bool {
	if !seatbeltAvailable() {
		return false
	}
	canApplyOnce.Do(func() {
		canApplyResult = probeSeatbeltApply()
	})
	return canApplyResult
}

func seatbeltUnavailableReason() string {
	if runtime.GOOS != "darwin" {
		return "the Seatbelt sandbox backend is only available on macOS"
	}
	return sandboxExec + " is not available"
}

// ProfileText renders a Seatbelt profile equivalent to Kilo Code's
// seatbelt policy generator.
func ProfileText(profile Profile) (string, error) {
	if len(profile.Filesystem.AllowWrite) == 0 {
		return "", errors.New("sandbox profile requires at least one writable path")
	}
	var allow []string
	for _, rule := range profile.Filesystem.AllowWrite {
		filter, err := pathFilter(rule)
		if err != nil {
			return "", err
		}
		allow = append(allow, filter)
	}
	var denyRead []string
	for _, rule := range profile.Filesystem.DenyRead {
		filter, err := pathFilter(rule)
		if err != nil {
			return "", err
		}
		denyRead = append(denyRead, filter)
	}
	read := "(allow file-read*)"
	if len(denyRead) > 0 {
		read = "(deny file-read*\n  (require-any " + strings.Join(denyRead, " ") + ")\n)\n(allow file-read*)"
	}
	var deny []string
	for _, rule := range profile.Filesystem.DenyWrite {
		filter, err := pathFilter(rule)
		if err != nil {
			return "", err
		}
		deny = append(deny, "(require-not "+filter+")")
	}
	for _, restriction := range profile.Filesystem.WriteRestrictions {
		rootFilter, err := pathFilter(restriction.Root)
		if err != nil {
			return "", err
		}
		if len(restriction.AllowWrite) == 0 {
			deny = append(deny, "(require-not "+rootFilter+")")
			continue
		}
		allowedFilters := make([]string, 0, len(restriction.AllowWrite))
		for _, rule := range restriction.AllowWrite {
			filter, err := pathFilter(rule)
			if err != nil {
				return "", err
			}
			allowedFilters = append(allowedFilters, filter)
		}
		deny = append(deny,
			"(require-not (require-all "+rootFilter+" (require-not (require-any "+strings.Join(allowedFilters, " ")+"))))",
		)
	}
	var exempt []string
	for _, rule := range profile.Filesystem.NameDenyExemptions {
		filter, err := pathFilter(rule)
		if err != nil {
			return "", err
		}
		exempt = append(exempt, filter)
	}
	for _, name := range profile.Filesystem.DenyNames {
		if strings.TrimSpace(name) == "" {
			continue
		}
		filter := `(regex #"(^|/)` + escapeRegex(name) + `(/|$)")`
		if len(exempt) > 0 {
			filter = "(require-all " + filter + " (require-not (require-any " + strings.Join(exempt, " ") + ")))"
		}
		deny = append(deny, "(require-not "+filter+")")
	}
	write := ""
	if len(allow) > 0 {
		write = "(allow file-write*\n  (require-all\n    (require-any " +
			strings.Join(allow, " ") + ")\n    " + strings.Join(deny, "\n    ") + "\n  )\n)"
	}
	mode := profile.Network.Mode
	if mode == "" {
		mode = NetworkDeny
	}
	network := ""
	switch mode {
	case NetworkAllow:
		network = "; sandbox network mode: allow\n(allow network-outbound)\n(allow network-inbound)"
	case NetworkDeny:
		network = "; sandbox network mode: deny\n" +
			`(deny network-outbound (with message "Hoxi sandbox denied outbound network access"))` + "\n" +
			"(allow network-inbound)"
	case NetworkLocal:
		network = "; sandbox network mode: local\n" +
			`(deny network-outbound (with message "Hoxi sandbox allows only local network access"))` + "\n" +
			`(allow network-outbound (remote ip "localhost:*"))` + "\n"
		if len(profile.Network.AllowUnixSockets) > 0 {
			var roots []string
			for _, rule := range profile.Network.AllowUnixSockets {
				filter, err := pathFilter(rule)
				if err != nil {
					return "", err
				}
				roots = append(roots, filter)
			}
			// Other programs' sockets (agent and IDE bridges, the DNS
			// resolver) stay unreachable.
			network += "(allow network-outbound (require-all (remote unix-socket) (require-any " + strings.Join(roots, " ") + ")))\n"
		}
		network += "(allow network-inbound)"
	default:
		return "", fmt.Errorf("unsupported sandbox network mode: %s", mode)
	}
	if len(profile.Network.DenySockets) > 0 {
		var sockets []string
		for _, rule := range profile.Network.DenySockets {
			filter, err := pathFilter(rule)
			if err != nil {
				return "", err
			}
			sockets = append(sockets, filter)
		}
		// Later Seatbelt rules win, so this narrows the allow above.
		network += "\n; credential agent sockets stay unreachable\n" +
			`(deny network-outbound (with message "Hoxi sandbox denied a credential agent socket") (require-any ` +
			strings.Join(sockets, " ") + "))"
	}
	var ports []string
	for _, group := range []struct {
		filter string
		ports  []int
	}{{"ip", profile.Network.DenyLoopbackPorts}, {"tcp", profile.Network.DenyLoopbackTCP}, {"udp", profile.Network.DenyLoopbackUDP}} {
		for _, port := range group.ports {
			if port <= 0 || port > 65535 {
				return "", fmt.Errorf("invalid sandbox loopback port: %d", port)
			}
			ports = append(ports, fmt.Sprintf(`(remote %s "localhost:%d")`, group.filter, port))
		}
	}
	if len(ports) > 0 {
		network += "\n; control ports, local proxies and other ports already in use stay unreachable\n" +
			`(deny network-outbound (with message "Hoxi sandbox denied a local port it did not open") (require-any ` +
			strings.Join(ports, " ") + "))"
	}
	if mode == NetworkDeny && len(profile.Network.AllowLoopbackTCPPorts) > 0 {
		var allowPorts []string
		for _, port := range profile.Network.AllowLoopbackTCPPorts {
			if port <= 0 || port > 65535 {
				return "", fmt.Errorf("invalid sandbox allowed loopback port: %d", port)
			}
			allowPorts = append(allowPorts, fmt.Sprintf(`(remote tcp "localhost:%d")`, port))
		}
		network += "\n; per-run authenticated host callback ports stay reachable under NetworkDeny\n" +
			"(allow network-outbound (require-any " + strings.Join(allowPorts, " ") + "))"
	}
	var denyExec []string
	for _, rule := range profile.Filesystem.DenyExec {
		filter, err := pathFilter(rule)
		if err != nil {
			return "", err
		}
		denyExec = append(denyExec, filter)
	}
	execRule := ""
	if len(denyExec) > 0 {
		execRule = "; protected read-only paths cannot be executed\n(deny process-exec\n  (require-any " + strings.Join(denyExec, " ") + ")\n)"
	}
	sections := []string{
		seatbeltBase,
		network,
		"; credential directories and secret files are unreadable\n" + read,
		write,
	}
	if execRule != "" {
		sections = append(sections, execRule)
	}
	if view := profile.partition; view != nil {
		sections = append(sections, "(deny network-bind)\n(deny network-inbound)")
		if view.brokerPort != 0 {
			if view.brokerPort < 1 || view.brokerPort > 65535 || view.brokerPort == view.listenPort || mode == NetworkAllow {
				return "", errors.New("invalid partition broker scope")
			}
			// After the snapshot denial: the broker was already listening when
			// this profile was built. No other host port is exempted.
			sections = append(sections, fmt.Sprintf(`(allow network-outbound (remote tcp "localhost:%d"))`, view.brokerPort))
		}
		if mode == NetworkLocal || mode == NetworkAllow {
			if view.listenPort != 0 {
				sections = append(sections, `(allow network-bind network-inbound (local tcp "localhost:*"))`)
			}
			sections = append(sections,
				"; scoped Chromium multi-process Mach rendezvous for local headless rendering\n"+
					"(allow mach-lookup\n"+
					"  (local-name-prefix \"org.chromium.Chromium.MachPortRendezvousServer.\")\n"+
					"  (global-name-prefix \"org.chromium.Chromium.MachPortRendezvousServer.\"))\n"+
					"(allow mach-register\n"+
					"  (local-name-prefix \"org.chromium.Chromium.MachPortRendezvousServer.\")\n"+
					"  (global-name-prefix \"org.chromium.Chromium.MachPortRendezvousServer.\"))",
			)
		} else if view.listenPort != 0 {
			sections = append(sections, fmt.Sprintf(`(allow network-bind network-inbound (local tcp "localhost:%d"))`, view.listenPort))
		}
		root, err := pathFilter(PathRule{Path: view.root, Kind: PathSubtree})
		if err != nil {
			return "", err
		}
		leaf, err := pathFilter(PathRule{Path: view.leaf, Kind: PathSubtree})
		if err != nil {
			return "", err
		}
		sections = append(sections, "(deny file-read* (require-all "+root+" (require-not "+leaf+")))")
		var ancestorFilters []string
		for cur := filepath.Dir(view.leaf); ; cur = filepath.Dir(cur) {
			f, err := pathFilter(PathRule{Path: cur, Kind: PathLiteral})
			if err != nil {
				return "", err
			}
			ancestorFilters = append(ancestorFilters, f)
			if cur == view.root || cur == filepath.Dir(cur) {
				break
			}
		}
		if len(ancestorFilters) > 0 {
			sections = append(sections, "(allow file-read-metadata (require-any "+strings.Join(ancestorFilters, " ")+"))")
		}
	}
	return strings.Join(sections, "\n"), nil
}

func pathFilter(rule PathRule) (string, error) {
	if rule.Kind == PathRegex {
		if strings.TrimSpace(rule.Path) == "" || strings.ContainsAny(rule.Path, "\"\n\r\x00") {
			return "", errors.New("sandbox path regex is empty or unquotable")
		}
		return `(regex #"` + rule.Path + `")`, nil
	}
	quoted, err := quoteProfilePath(rule.Path)
	if err != nil {
		return "", err
	}
	if rule.Kind == PathLiteral {
		return "(literal " + quoted + ")", nil
	}
	return "(require-any (literal " + quoted + ") (subpath " + quoted + "))", nil
}

func quoteProfilePath(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("sandbox path is empty")
	}
	for _, r := range path {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("sandbox path contains a control character: %q", path)
		}
	}
	escaped := strings.ReplaceAll(path, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`, nil
}

func escapeRegex(value string) string {
	var b strings.Builder
	for _, r := range value {
		if strings.ContainsRune(`.*+?()[]{}^$|\`, r) {
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// seatbeltWrapShell confines a shell command line, matching Kilo's launch.shell path.
func seatbeltWrapShell(profile Profile, command string) (string, []string, error) {
	text, err := ProfileText(profile)
	if err != nil {
		return "", nil, err
	}
	args := []string{"-p", text, "--", "/bin/sh", "-c", command}
	return sandboxExec, args, nil
}

// seatbeltWrapExec confines a directly spawned executable.
func seatbeltWrapExec(profile Profile, bin string, args []string) (string, []string, error) {
	text, err := ProfileText(profile)
	if err != nil {
		return "", nil, err
	}
	wrapped := []string{"-p", text, "--", bin}
	wrapped = append(wrapped, args...)
	return sandboxExec, wrapped, nil
}

func seatbeltWrapProfileFile(profilePath, bin string, args []string) (string, []string, error) {
	if strings.TrimSpace(profilePath) == "" {
		return "", nil, errors.New("sandbox profile path is required")
	}
	wrapped := make([]string, 0, 4+len(args))
	wrapped = append(wrapped, "-f", profilePath, "--", bin)
	wrapped = append(wrapped, args...)
	return sandboxExec, wrapped, nil
}
