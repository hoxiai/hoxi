package updater

import (
	"debug/pe"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// windowsExecutableHasEmbeddedSignature checks whether a PE binary declares an
// embedded Authenticode certificate table entry. This is a fast structural
// check, not a trust verification; actual Windows trust and signer matching
// remain mandatory whenever a binary carries an embedded signature.
func windowsExecutableHasEmbeddedSignature(path string) bool {
	f, err := pe.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	switch h := f.OptionalHeader.(type) {
	case *pe.OptionalHeader64:
		if h.NumberOfRvaAndSizes > pe.IMAGE_DIRECTORY_ENTRY_SECURITY {
			entry := h.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_SECURITY]
			return entry.VirtualAddress != 0 && entry.Size != 0
		}
	case *pe.OptionalHeader32:
		if h.NumberOfRvaAndSizes > pe.IMAGE_DIRECTORY_ENTRY_SECURITY {
			entry := h.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_SECURITY]
			return entry.VirtualAddress != 0 && entry.Size != 0
		}
	}
	return false
}

// resolveWindowsCurrentPublisherKey determines whether the currently running
// Windows installation enforces Authenticode publisher pinning.
//
// If the current executable has an embedded signature, trust verification is
// mandatory and fails closed so a signed installation can never silently
// downgrade to unsigned or untrusted updates. If the current executable is
// unsigned (e.g., official builds distributed without a Windows code-signing
// certificate), it returns ("", false, nil) so updates rely on HTTPS + SHA-256
// archive verification, PE architecture checks, and --version verification.
func resolveWindowsCurrentPublisherKey(
	exePath string,
	hasEmbeddedSig func(string) bool,
	signerKey func(string) (string, error),
) (publisherKey string, requireSigned bool, err error) {
	if !hasEmbeddedSig(exePath) {
		return "", false, nil
	}
	key, err := signerKey(exePath)
	if err != nil {
		return "", true, fmt.Errorf("this signed installation failed Authenticode verification; download the official signed installer manually: %w", err)
	}
	if key == "" {
		return "", true, errors.New("this signed installation has no trusted publisher key; download the official signed installer manually")
	}
	return key, true, nil
}

func verifyWindowsStagePublisher(stageDir, expectedKey string, signerKey func(string) (string, error)) error {
	if expectedKey == "" {
		return errors.New("no trusted publisher key for this installation")
	}
	for _, name := range []string{"Hoxi.exe", "opencode.exe", "sqlite3.exe"} {
		path := filepath.Join(stageDir, name)
		info, err := os.Lstat(path)
		if name != "Hoxi.exe" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect staged %s: %w", name, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("staged %s is not a regular file", name)
		}
		key, err := signerKey(path)
		if err != nil {
			return fmt.Errorf("verify staged %s: %w", name, err)
		}
		if key != expectedKey {
			return fmt.Errorf("staged %s has a different publisher key; download the official installer manually if the signing key has changed", name)
		}
	}
	return nil
}

// verifyWindowsStagedBinaries validates extracted executables before execution
// or replacement.
//
//   - When requireSigned is true (current install is Authenticode-signed), every
//     staged executable must have a valid Windows-trusted signature matching
//     expectedKey.
//   - When requireSigned is false (current install is unsigned), staged files
//     must be regular files. If the staged Hoxi.exe carries an embedded
//     signature (such as when transitioning onto a future signed release),
//     Windows Authenticode trust and same-publisher matching are enforced across
//     all staged binaries.
func verifyWindowsStagedBinaries(
	stageDir, expectedKey string,
	requireSigned bool,
	hasEmbeddedSig func(string) bool,
	signerKey func(string) (string, error),
) error {
	if requireSigned {
		return verifyWindowsStagePublisher(stageDir, expectedKey, signerKey)
	}
	stagedHoxi := filepath.Join(stageDir, "Hoxi.exe")
	info, err := os.Lstat(stagedHoxi)
	if err != nil {
		return fmt.Errorf("inspect staged Hoxi.exe: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("staged Hoxi.exe is not a regular file")
	}
	if hasEmbeddedSig(stagedHoxi) {
		stagedKey, err := signerKey(stagedHoxi)
		if err != nil {
			return fmt.Errorf("verify staged Hoxi.exe: %w", err)
		}
		if stagedKey == "" {
			return errors.New("verify staged Hoxi.exe: Authenticode signer has no public key")
		}
		return verifyWindowsStagePublisher(stageDir, stagedKey, signerKey)
	}
	for _, name := range []string{"opencode.exe", "sqlite3.exe"} {
		path := filepath.Join(stageDir, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect staged %s: %w", name, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("staged %s is not a regular file", name)
		}
	}
	return nil
}
