//go:build linux

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hoxiai/hoxi/internal/subproc"
)

var (
	bwrapTrustedCandidates = []string{"/usr/bin/bwrap", "/bin/bwrap"}

	bwrapProbeOnce   sync.Once
	bwrapProbeResult bwrapStatus
)

type bwrapStatus struct {
	path      string
	available bool
	reason    string
}

// BackendName identifies the active OS confinement engine on this platform.
func BackendName() string {
	return "bwrap"
}

// Available reports whether a trusted system bubblewrap binary is installed
// AND can actually create an isolated user/network namespace in this
// environment (so AppArmor-restricted hosts or unprivileged containers fall
// back cleanly to interactive approval instead of failing every wrapped command).
func Available() bool {
	return probeBwrapStatus().available
}

// CanApply reports whether the current process can enter a Linux bubblewrap
// sandbox with user and network namespace isolation.
func CanApply() bool {
	return probeBwrapStatus().available
}

func UnavailableReason() string {
	st := probeBwrapStatus()
	if st.available {
		return ""
	}
	if st.reason != "" {
		return st.reason
	}
	return "Linux OS sandbox requires bubblewrap (bwrap) installed at /usr/bin/bwrap"
}

// WrapShell confines a shell command line using Linux bubblewrap (bwrap).
func WrapShell(profile Profile, command string) (string, []string, error) {
	return WrapExec(profile, "/bin/sh", []string{"-c", command})
}

// WrapExec confines a directly spawned executable using Linux bubblewrap (bwrap).
func WrapExec(profile Profile, bin string, args []string) (string, []string, error) {
	st := probeBwrapStatus()
	if !st.available {
		return "", nil, errors.New(UnavailableReason())
	}
	bwrapArgs, err := BuildBwrapArgs(profile)
	if err != nil {
		return "", nil, err
	}
	wrapped := make([]string, 0, len(bwrapArgs)+2+len(args))
	wrapped = append(wrapped, bwrapArgs...)
	wrapped = append(wrapped, "--", bin)
	wrapped = append(wrapped, args...)
	return st.path, wrapped, nil
}

// WrapProfileFile confines bin+args using a trusted on-demand BwrapPlan JSON
// file written by Manager.WriteOnDemandWithScope.
func WrapProfileFile(profilePath, bin string, args []string) (string, []string, error) {
	st := probeBwrapStatus()
	if !st.available {
		return "", nil, errors.New(UnavailableReason())
	}
	raw, err := os.ReadFile(strings.TrimSpace(profilePath))
	if err != nil {
		return "", nil, fmt.Errorf("read bwrap sandbox profile: %w", err)
	}
	plan, err := ParseBwrapPlanJSON(raw)
	if err != nil {
		return "", nil, err
	}
	wrapped := make([]string, 0, len(plan.Args)+2+len(args))
	wrapped = append(wrapped, plan.Args...)
	wrapped = append(wrapped, "--", bin)
	wrapped = append(wrapped, args...)
	return st.path, wrapped, nil
}

func onDemandProfileExtension() string {
	return ".bwrap.json"
}

func renderOnDemandProfile(profile Profile) (string, error) {
	return RenderBwrapPlanJSON(profile)
}

func probeBwrapStatus() bwrapStatus {
	bwrapProbeOnce.Do(func() {
		bwrapProbeResult = detectBwrapStatus(bwrapTrustedCandidates)
	})
	return bwrapProbeResult
}

func detectBwrapStatus(candidates []string) bwrapStatus {
	path, untrustedReason := findTrustedBwrap(candidates)
	if path == "" {
		if untrustedReason != "" {
			return bwrapStatus{reason: untrustedReason}
		}
		return bwrapStatus{reason: "Linux OS sandbox requires bubblewrap (bwrap) installed at /usr/bin/bwrap"}
	}
	if !probeBwrapApply(path) {
		return bwrapStatus{
			path:   path,
			reason: "bubblewrap (bwrap) cannot create a user/network namespace in this environment (check AppArmor or container permissions)",
		}
	}
	return bwrapStatus{
		path:      path,
		available: true,
	}
}

// findTrustedBwrap locates bubblewrap strictly from trusted system paths and
// verifies that its resolved target is a root-owned, non-group/world-writable
// executable binary (never trusting arbitrary user PATH entries).
func findTrustedBwrap(candidates []string) (string, string) {
	var untrustedReason string
	for _, candidate := range candidates {
		if _, err := os.Lstat(candidate); err != nil {
			continue
		}
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			untrustedReason = fmt.Sprintf("bubblewrap at %s could not be resolved: %v", candidate, err)
			continue
		}
		st, err := os.Lstat(resolved)
		if err != nil {
			untrustedReason = fmt.Sprintf("bubblewrap at %s could not be inspected: %v", resolved, err)
			continue
		}
		if err := verifyTrustedSystemBinary(resolved, st); err != nil {
			untrustedReason = err.Error()
			continue
		}
		return resolved, ""
	}
	return "", untrustedReason
}

func verifyTrustedSystemBinary(path string, st os.FileInfo) error {
	if !st.Mode().IsRegular() {
		return fmt.Errorf("bubblewrap at %s is not a regular file", path)
	}
	if st.Mode()&0o111 == 0 {
		return fmt.Errorf("bubblewrap at %s is not executable", path)
	}
	if st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("bubblewrap at %s must not be group- or world-writable (mode %04o)", path, st.Mode().Perm())
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || sys.Uid != 0 {
		return fmt.Errorf("bubblewrap at %s must be owned by root", path)
	}
	return nil
}

func probeBwrapApply(bwrapPath string) bool {
	trueBin := "/bin/true"
	if _, err := os.Stat(trueBin); err != nil {
		trueBin = "/usr/bin/true"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return subproc.CommandContext(
		ctx,
		bwrapPath,
		"--die-with-parent",
		"--new-session",
		"--unshare-pid",
		"--unshare-net",
		"--ro-bind", "/", "/",
		"--proc", "/proc",
		"--dev", "/dev",
		"--",
		trueBin,
	).Run() == nil
}
