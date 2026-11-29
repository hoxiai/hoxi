//go:build !darwin && !linux

package sandbox

import "errors"

// BackendName identifies the active OS confinement engine on this platform.
func BackendName() string {
	return ""
}

// Available reports whether OS-level confinement is installed on this platform.
func Available() bool {
	return false
}

// CanApply reports whether the current process can enter an OS sandbox.
func CanApply() bool {
	return false
}

func UnavailableReason() string {
	return "the OS sandbox backend is only available on macOS and Linux"
}

// WrapShell confines a shell command line on supported platforms.
func WrapShell(profile Profile, command string) (string, []string, error) {
	return "", nil, errors.New(UnavailableReason())
}

// WrapExec confines a directly spawned executable on supported platforms.
func WrapExec(profile Profile, bin string, args []string) (string, []string, error) {
	return "", nil, errors.New(UnavailableReason())
}

// WrapProfileFile confines bin+args using a trusted on-demand profile file.
func WrapProfileFile(profilePath, bin string, args []string) (string, []string, error) {
	return "", nil, errors.New(UnavailableReason())
}

func onDemandProfileExtension() string {
	return ".sb"
}

func renderOnDemandProfile(profile Profile) (string, error) {
	return ProfileText(profile)
}
