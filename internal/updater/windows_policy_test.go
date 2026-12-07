package updater

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildMinimalPE64(t *testing.T, securityRVA, securitySize uint32) string {
	t.Helper()
	// DOS header (0x40 bytes, e_lfanew at 0x3c = 0x40)
	// PE signature (4 bytes) + COFF header (20 bytes) + PE32+ OptionalHeader (240 bytes)
	buf := make([]byte, 0x40+4+20+240)
	buf[0] = 'M'
	buf[1] = 'Z'
	binary.LittleEndian.PutUint32(buf[0x3c:0x40], 0x40)
	copy(buf[0x40:0x44], []byte{'P', 'E', 0, 0})
	// COFF header at 0x44: Machine=AMD64 (0x8664), SizeOfOptionalHeader=240
	binary.LittleEndian.PutUint16(buf[0x44:0x46], 0x8664)
	binary.LittleEndian.PutUint16(buf[0x44+16:0x44+18], 240)
	// PE32+ OptionalHeader at 0x58: Magic=0x20b, NumberOfRvaAndSizes=16 at offset 108
	opt := 0x58
	binary.LittleEndian.PutUint16(buf[opt:opt+2], 0x20b)
	binary.LittleEndian.PutUint32(buf[opt+108:opt+112], 16)
	// IMAGE_DIRECTORY_ENTRY_SECURITY is index 4 (offset 112 + 4*8 = 144)
	binary.LittleEndian.PutUint32(buf[opt+144:opt+148], securityRVA)
	binary.LittleEndian.PutUint32(buf[opt+148:opt+152], securitySize)

	p := filepath.Join(t.TempDir(), "Hoxi.exe")
	if err := os.WriteFile(p, buf, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWindowsExecutableHasEmbeddedSignature(t *testing.T) {
	unsigned := buildMinimalPE64(t, 0, 0)
	if windowsExecutableHasEmbeddedSignature(unsigned) {
		t.Fatal("unsigned PE64 should report no embedded signature")
	}
	signed := buildMinimalPE64(t, 0x4000, 0x1200)
	if !windowsExecutableHasEmbeddedSignature(signed) {
		t.Fatal("PE64 with non-zero security directory should report embedded signature")
	}
	nonPE := filepath.Join(t.TempDir(), "not-a-pe.exe")
	if err := os.WriteFile(nonPE, []byte("plain text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if windowsExecutableHasEmbeddedSignature(nonPE) {
		t.Fatal("non-PE file should report no embedded signature")
	}
}

func TestResolveWindowsCurrentPublisherKey(t *testing.T) {
	t.Run("unsigned installation allows checksum-backed update without invoking signer", func(t *testing.T) {
		called := false
		key, requireSigned, err := resolveWindowsCurrentPublisherKey(
			"Hoxi.exe",
			func(string) bool { return false },
			func(string) (string, error) {
				called = true
				return "", errors.New("should not run")
			},
		)
		if err != nil || key != "" || requireSigned || called {
			t.Fatalf("got (%q, %v, %v, called=%v), want (\"\", false, nil, called=false)", key, requireSigned, err, called)
		}
	})

	t.Run("signed installation pins verified publisher key", func(t *testing.T) {
		key, requireSigned, err := resolveWindowsCurrentPublisherKey(
			"Hoxi.exe",
			func(string) bool { return true },
			func(string) (string, error) { return "publisher-A", nil },
		)
		if err != nil || key != "publisher-A" || !requireSigned {
			t.Fatalf("got (%q, %v, %v), want (\"publisher-A\", true, nil)", key, requireSigned, err)
		}
	})

	t.Run("signed installation fails closed when Authenticode trust fails", func(t *testing.T) {
		key, requireSigned, err := resolveWindowsCurrentPublisherKey(
			"Hoxi.exe",
			func(string) bool { return true },
			func(string) (string, error) { return "", errors.New("untrusted root") },
		)
		if err == nil || !strings.Contains(err.Error(), "Authenticode verification") || !requireSigned || key != "" {
			t.Fatalf("got (%q, %v, %v), want Authenticode verification error with requireSigned=true", key, requireSigned, err)
		}
	})

	t.Run("signed installation fails closed when signer key is empty", func(t *testing.T) {
		_, requireSigned, err := resolveWindowsCurrentPublisherKey(
			"Hoxi.exe",
			func(string) bool { return true },
			func(string) (string, error) { return "", nil },
		)
		if err == nil || !strings.Contains(err.Error(), "no trusted publisher key") || !requireSigned {
			t.Fatalf("got (requireSigned=%v, err=%v), want empty publisher key error", requireSigned, err)
		}
	})
}

func TestVerifyWindowsStagedBinaries(t *testing.T) {
	for _, tc := range []struct {
		name          string
		requireSigned bool
		expectedKey   string
		sidecar       string
		hoxiHasSig    bool
		hoxiKey       string
		hoxiKeyErr    string
		sidecarKey    string
		wantErr       string
	}{
		{
			name:          "signed install accepts same publisher app only",
			requireSigned: true,
			expectedKey:   "publisher-A",
			hoxiHasSig:    true,
			hoxiKey:       "publisher-A",
		},
		{
			name:          "signed install accepts same publisher sidecar",
			requireSigned: true,
			expectedKey:   "publisher-A",
			sidecar:       "opencode.exe",
			hoxiHasSig:    true,
			hoxiKey:       "publisher-A",
			sidecarKey:    "publisher-A",
		},
		{
			name:          "signed install rejects unsigned downgrade",
			requireSigned: true,
			expectedKey:   "publisher-A",
			hoxiHasSig:    false,
			hoxiKeyErr:    "signature verification failed",
			wantErr:       "signature verification failed",
		},
		{
			name:          "signed install rejects different publisher sidecar",
			requireSigned: true,
			expectedKey:   "publisher-A",
			sidecar:       "sqlite3.exe",
			hoxiHasSig:    true,
			hoxiKey:       "publisher-A",
			sidecarKey:    "publisher-B",
			wantErr:       "different publisher key",
		},
		{
			name:          "signed install rejects unsigned sidecar",
			requireSigned: true,
			expectedKey:   "publisher-A",
			sidecar:       "opencode.exe",
			hoxiHasSig:    true,
			hoxiKey:       "publisher-A",
			wantErr:       "signature verification failed",
		},
		{
			name:          "signed install rejects empty expected key",
			requireSigned: true,
			expectedKey:   "",
			hoxiHasSig:    true,
			hoxiKey:       "publisher-A",
			wantErr:       "no trusted publisher",
		},
		{
			name:          "unsigned install accepts unsigned app only",
			requireSigned: false,
			hoxiHasSig:    false,
		},
		{
			name:          "unsigned install accepts unsigned app and sidecar",
			requireSigned: false,
			sidecar:       "opencode.exe",
			hoxiHasSig:    false,
		},
		{
			name:          "unsigned install upgrading to signed release verifies trusted signature",
			requireSigned: false,
			sidecar:       "opencode.exe",
			hoxiHasSig:    true,
			hoxiKey:       "publisher-A",
			sidecarKey:    "publisher-A",
		},
		{
			name:          "unsigned install upgrading to tampered signed app is rejected",
			requireSigned: false,
			hoxiHasSig:    true,
			hoxiKeyErr:    "Authenticode status Invalid",
			wantErr:       "Authenticode status Invalid",
		},
		{
			name:          "unsigned install upgrading to signed app with mismatched sidecar is rejected",
			requireSigned: false,
			sidecar:       "opencode.exe",
			hoxiHasSig:    true,
			hoxiKey:       "publisher-A",
			sidecarKey:    "publisher-B",
			wantErr:       "different publisher key",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"Hoxi.exe", tc.sidecar} {
				if name != "" {
					if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			err := verifyWindowsStagedBinaries(
				dir,
				tc.expectedKey,
				tc.requireSigned,
				func(path string) bool {
					return filepath.Base(path) == "Hoxi.exe" && tc.hoxiHasSig
				},
				func(path string) (string, error) {
					if filepath.Base(path) == "Hoxi.exe" {
						if tc.hoxiKeyErr != "" {
							return "", errors.New(tc.hoxiKeyErr)
						}
						return tc.hoxiKey, nil
					}
					if tc.sidecarKey == "" {
						return "", errors.New("signature verification failed")
					}
					return tc.sidecarKey, nil
				},
			)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("got error %v, want substring %q", err, tc.wantErr)
			}
		})
	}

	t.Run("unsigned install rejects missing or non-regular staged files", func(t *testing.T) {
		emptyDir := t.TempDir()
		if err := verifyWindowsStagedBinaries(emptyDir, "", false, func(string) bool { return false }, nil); err == nil {
			t.Fatal("expected error when Hoxi.exe is missing")
		}
		dirWithSubdir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dirWithSubdir, "Hoxi.exe"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := verifyWindowsStagedBinaries(dirWithSubdir, "", false, func(string) bool { return false }, nil); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("expected non-regular error for directory Hoxi.exe, got %v", err)
		}
		dirWithBadSidecar := t.TempDir()
		if err := os.WriteFile(filepath.Join(dirWithBadSidecar, "Hoxi.exe"), []byte("exe"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dirWithBadSidecar, "opencode.exe"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := verifyWindowsStagedBinaries(dirWithBadSidecar, "", false, func(string) bool { return false }, nil); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("expected non-regular error for directory opencode.exe, got %v", err)
		}
	})
}
