//go:build darwin

package sandbox

// BackendName identifies the active OS confinement engine on this platform.
func BackendName() string {
	return "seatbelt"
}

// Available reports whether OS-level confinement is installed on this platform.
func Available() bool {
	return seatbeltAvailable()
}

// CanApply reports whether the current process can actually enter a Seatbelt
// sandbox via /usr/bin/sandbox-exec (returns false when already confined inside
// an outer macOS Seatbelt sandbox that forbids nested sandbox_apply).
func CanApply() bool {
	return seatbeltCanApply()
}

func UnavailableReason() string {
	return seatbeltUnavailableReason()
}

// WrapShell confines a shell command line using macOS Seatbelt.
func WrapShell(profile Profile, command string) (string, []string, error) {
	return seatbeltWrapShell(profile, command)
}

// WrapExec confines a directly spawned executable using macOS Seatbelt.
func WrapExec(profile Profile, bin string, args []string) (string, []string, error) {
	return seatbeltWrapExec(profile, bin, args)
}

// WrapProfileFile confines bin+args using a trusted on-demand Seatbelt profile
// file written by Manager.WriteOnDemandWithScope.
func WrapProfileFile(profilePath, bin string, args []string) (string, []string, error) {
	return seatbeltWrapProfileFile(profilePath, bin, args)
}

func onDemandProfileExtension() string {
	return ".sb"
}

func renderOnDemandProfile(profile Profile) (string, error) {
	return ProfileText(profile)
}
