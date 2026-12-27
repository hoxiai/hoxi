package sandbox

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

func TestPartitionView(t *testing.T) {
	home := resolvePathSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", "")
	root := hoxipaths.WorkStoresDir()
	leaf := filepath.Join(root, "demo", "one")
	sibling := filepath.Join(root, "demo", "two")
	scratch := resolvePathSymlinks(t.TempDir())
	secret := filepath.Join(home, ".ssh")
	for _, path := range []string{leaf, secret, hoxipaths.WorkRuntimesDir()} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{root, filepath.Dir(leaf), home, scratch, filepath.Join(root, "missing")} {
		if _, err := partitionProfile(NetworkDeny, scratch, root, bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	p, err := partitionProfile(NetworkDeny, scratch, root, leaf)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Filesystem.AllowWrite) != 2 || !hasPathRule(p.Filesystem.AllowWrite, leaf, PathSubtree) || !hasPathRule(p.Filesystem.DenyRead, secret, PathSubtree) {
		t.Fatal("invalid partition profile")
	}
	if err := os.MkdirAll(sibling, 0700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{sibling, secret} {
		if err := os.WriteFile(filepath.Join(dir, "private"), []byte("hidden"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if BackendName() == "" {
		bin, args, err := WrapPartitionedExec(NetworkDeny, 0, scratch, root, leaf, "program", nil)
		if err == nil || bin != "" || len(args) != 0 {
			t.Fatal("partitioned execution must fail closed without an OS backend")
		}
		return
	}
	args, err := BuildBwrapArgs(p)
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(args, " ")
	mask := strings.Index(plan, "--tmpfs "+root+" --dir "+leaf+" --remount-ro "+root)
	if mask < 0 || strings.Index(plan, "--bind "+leaf+" "+leaf) < mask || !slices.Contains(args, "--unshare-net") || slices.Contains(args, sibling) {
		t.Fatalf("invalid partition mount order: %s", plan)
	}
	if !CanApply() {
		t.Skip("OS sandbox unavailable")
	}
	check := func(script string, allowed bool) {
		t.Helper()
		bin, args, err := WrapPartitionedExec(NetworkDeny, 0, scratch, root, leaf, "/bin/sh", []string{"-c", script})
		if err != nil {
			t.Fatal(err)
		}
		if err := runCommand(bin, args...); (err == nil) != allowed {
			t.Fatalf("%q allowed=%t: %v", script, allowed, err)
		}
	}
	for _, dir := range []string{leaf, scratch} {
		check("echo ok > "+shellQuote(filepath.Join(dir, "ok"))+" && cat "+shellQuote(filepath.Join(dir, "ok")), true)
	}
	for _, dir := range []string{sibling, secret} {
		check("cat "+shellQuote(filepath.Join(dir, "private")), false)
	}
	for _, dir := range []string{sibling, hoxipaths.WorkRuntimesDir(), home} {
		check("echo no > "+shellQuote(filepath.Join(dir, "no")), false)
	}
}

func TestPartitionSeatbeltAllowsAncestorMetadataAndRejectsLibrary(t *testing.T) {
	home := resolvePathSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", "")
	root := hoxipaths.WorkStoresDir()
	leaf := filepath.Join(root, "demo", "one")
	scratch := resolvePathSymlinks(t.TempDir())
	homeLib := filepath.Join(home, "Library", "LaunchAgents")
	for _, path := range []string{leaf, homeLib} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := InstallerProfile(NetworkDeny, scratch, homeLib); err == nil {
		t.Fatal("expected InstallerProfile to reject ~/Library/LaunchAgents")
	}
	p, err := partitionProfile(NetworkDeny, scratch, root, leaf)
	if err != nil {
		t.Fatal(err)
	}
	text, err := ProfileText(p)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := quoteProfilePath(filepath.Dir(leaf))
	if err != nil || !strings.Contains(text, "(allow file-read-metadata") || !strings.Contains(text, parent) {
		t.Fatalf("expected Seatbelt profile to allow ancestor metadata for realpath, got:\n%s", text)
	}
	p.partition.listenPort = 18080
	if _, err := BuildBwrapArgs(p); err == nil {
		t.Fatal("expected BuildBwrapArgs to reject listenPort under isolated network mode")
	}
}

func TestPartitionSeatbeltNetworkLocalRenderAndRejection(t *testing.T) {
	home := resolvePathSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", "")
	root := hoxipaths.WorkStoresDir()
	leaf := filepath.Join(root, "demo", "one")
	scratch := resolvePathSymlinks(t.TempDir())
	if err := os.MkdirAll(leaf, 0700); err != nil {
		t.Fatal(err)
	}

	// 1. NetworkDeny partition stays pinned to its single listenPort with no mach-register.
	denyProf, err := partitionProfile(NetworkDeny, scratch, root, leaf)
	if err != nil {
		t.Fatal(err)
	}
	denyProf.partition.listenPort = 18080
	denyText, err := ProfileText(denyProf)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(denyText, `(allow network-bind network-inbound (local tcp "localhost:18080"))`) {
		t.Fatalf("expected single listenPort allow in NetworkDeny:\n%s", denyText)
	}
	if strings.Contains(denyText, `(local tcp "localhost:*")`) || strings.Contains(denyText, "(allow mach-register") {
		t.Fatalf("NetworkDeny must not allow wildcard localhost bind or mach-register:\n%s", denyText)
	}
	for _, want := range []string{
		`(sysctl-name "kern.hv_vmm_present")`,
		`(iokit-registry-entry-class "IOSurfaceRootUserClient")`,
		`(iokit-registry-entry-class "AGXDeviceUserClient")`,
		`(iokit-registry-entry-class "H11ANEInDirectPathClient")`,
		`(xpc-service-name "com.apple.MTLCompilerService")`,
	} {
		if !strings.Contains(denyText, want) {
			t.Fatalf("expected Vision/Metal rule %s in Seatbelt profile", want)
		}
	}
	if strings.LastIndex(denyText, `(deny mach-lookup`) < strings.LastIndex(denyText, `(xpc-service-name "com.apple.MTLCompilerService")`) {
		t.Fatalf("container mach-lookup deny rules must remain after base allow rules")
	}

	// 2. NetworkLocal partition without listenPort keeps network-bind denied.
	var localNoPort Profile
	if BackendName() == "" {
		// Exercise the Seatbelt renderer without requiring macOS netstat on
		// hosts where the OS sandbox cannot run. Never execute this fixture.
		localNoPort = cloneProfile(denyProf)
		localNoPort.Network.Mode = NetworkLocal
		localNoPort.partition = &partitionView{root: root, leaf: leaf}
	} else {
		localNoPort, err = partitionProfile(NetworkLocal, scratch, root, leaf)
		if err != nil {
			t.Fatal(err)
		}
	}
	localNoPortText, err := ProfileText(localNoPort)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(localNoPortText, "(allow network-bind") {
		t.Fatalf("NetworkLocal partition without listenPort must not allow network-bind:\n%s", localNoPortText)
	}

	// 3. NetworkLocal partition with listenPort allows loopback-only binds + scoped Chromium Mach rendezvous.
	localProf := cloneProfile(localNoPort)
	localProf.partition = &partitionView{root: root, leaf: leaf, listenPort: 18080}
	localText, err := ProfileText(localProf)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(localText, `(allow network-bind network-inbound (local tcp "localhost:*"))`) {
		t.Fatalf("expected localhost:* bind rule for NetworkLocal HTTP partition:\n%s", localText)
	}
	if !strings.Contains(localText, `(local-name-prefix "org.chromium.Chromium.MachPortRendezvousServer.")`) {
		t.Fatalf("expected scoped Chromium Mach rendezvous rule:\n%s", localText)
	}
	if strings.Contains(localText, "(allow mach-register)\n") || strings.Contains(localText, "(allow mach-lookup)\n") {
		t.Fatalf("must never allow unscoped mach-register or mach-lookup:\n%s", localText)
	}

	if runtime.GOOS != "darwin" || !CanApply() {
		return
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable for live Seatbelt socket probes")
	}

	// Warm the on-demand cache first. A partition must use a fresh snapshot,
	// including services that have only just opened a listener.
	if _, _, err := ListeningLocalPorts(); err != nil {
		t.Fatal(err)
	}
	preLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer preLn.Close()
	prePort := preLn.Addr().(*net.TCPAddr).Port

	runPy := func(mode NetworkMode, listenPort int, code string) error {
		bin, args, err := WrapPartitionedExec(mode, listenPort, scratch, root, leaf, py, []string{"-c", code})
		if err != nil {
			return err
		}
		return runCommand(bin, args...)
	}

	// Positive: NetworkLocal HTTP partition can bind a fresh ephemeral loopback port and connect to it.
	selfLoopback := `import socket
s = socket.socket()
s.bind(('127.0.0.1', 0))
s.listen(1)
port = s.getsockname()[1]
c = socket.create_connection(('127.0.0.1', port), timeout=2)
conn, _ = s.accept()
conn.close(); c.close(); s.close()`
	if err := runPy(NetworkLocal, 18080, selfLoopback); err != nil {
		t.Fatalf("expected NetworkLocal partition to bind and reach its own ephemeral loopback port: %v", err)
	}

	// Negative: NetworkLocal partition must still block connecting to pre-existing host loopback ports.
	connectPre := fmt.Sprintf(`import socket
c = socket.create_connection(('127.0.0.1', %d), timeout=2)
c.close()`, prePort)
	if err := runPy(NetworkLocal, 18080, connectPre); err == nil {
		t.Fatalf("expected NetworkLocal partition to block pre-existing host port %d", prePort)
	}

	// Negative: NetworkLocal partition must still deny UDP binds (TCP localhost only).
	bindUDP := `import socket
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.bind(('127.0.0.1', 0))
s.close()`
	if err := runPy(NetworkLocal, 18080, bindUDP); err == nil {
		t.Fatal("expected NetworkLocal partition to deny UDP bind")
	}

	// Negative: NetworkLocal partition must still deny outbound connections to non-loopback IPs.
	connectExt := `import socket
c = socket.create_connection(('1.1.1.1', 443), timeout=2)
c.close()`
	if err := runPy(NetworkLocal, 18080, connectExt); err == nil {
		t.Fatal("expected NetworkLocal partition to deny external outbound connection")
	}

	// Negative: NetworkDeny partition must still block binding any port other than its assigned listenPort.
	bindOther := `import socket
s = socket.socket()
s.bind(('127.0.0.1', 0))
s.close()`
	if err := runPy(NetworkDeny, 18080, bindOther); err == nil {
		t.Fatal("expected NetworkDeny partition to deny arbitrary loopback port bind")
	}
	saved := netstatPath
	defer func() { netstatPath = saved }()
	netstatPath = filepath.Join(t.TempDir(), "missing-netstat")
	if _, err := partitionProfile(NetworkLocal, scratch, root, leaf); err == nil {
		t.Fatal("partition allowed local networking without a fresh port snapshot")
	}
}
