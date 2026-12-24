package browser

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Stable error text also travels through CLI tool envelopes. Do not expose
// local executable paths to the model or try a different pinned browser.
var ErrEngineMissing = errors.New("automation browser unavailable: install Chrome, Edge or Chromium, or choose a browser in Settings")

type enginePreference struct{ name, custom, fingerprint string }
type executable struct{ name, path string }

var engineOrder = []string{"chrome", "edge", "chromium"}

func ValidEngine(name string) bool {
	switch name {
	case "", "auto", "chrome", "edge", "chromium", "custom":
		return true
	}
	return false
}

func (e executable) namespace() string {
	switch e.name {
	case "custom":
		// Keep logins across updates at the same approved location, never
		// across different installations (e.g. stable vs. testing builds).
		return filepath.Join("custom", profileHash(e.path), "profile")
	case "edge", "chromium":
		return e.name
	}
	return "" // Keep existing Chrome profiles in place.
}

func (s *Service) SetEngine(cfg Settings) {
	s.mu.Lock()
	s.engine = enginePreference{cfg.Engine, cfg.CustomExecutable, cfg.CustomSHA256}
	s.mu.Unlock()
}

func (s *Service) enginePreference() enginePreference {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.engine
}

// EngineStatus is desktop-only. No executable path leaves the host.
type EngineStatus struct {
	Engine    string   `json:"engine"`
	Detected  []string `json:"detected"`
	Effective string   `json:"effective"`
	Custom    string   `json:"customName,omitempty"`
}

func (s *Service) EngineStatus() EngineStatus {
	p := s.enginePreference()
	status := EngineStatus{Engine: p.name, Detected: []string{}}
	if status.Engine == "" {
		status.Engine = "auto"
	}
	for _, name := range engineOrder {
		if findEngine(name) != "" {
			status.Detected = append(status.Detected, name)
		}
	}
	selected := p.resolve()
	status.Effective = selected.name
	if selected.name == "custom" {
		status.Custom = filepath.Base(selected.path)
	}
	return status
}

func (p enginePreference) resolve() executable {
	return p.resolveWith(findEngine)
}

func (p enginePreference) resolveWith(find func(string) string) executable {
	if p.name == "custom" {
		if path, digest, err := InspectPickedBrowser(p.custom); err == nil && digest == p.fingerprint && path == p.custom {
			return executable{"custom", path}
		}
		return executable{}
	}
	for _, name := range engineOrder {
		if p.name == "" || p.name == "auto" || p.name == name {
			if path := find(name); path != "" {
				return executable{name, path}
			}
		}
	}
	return executable{}
}

func resolveBrowserExecPath() string { return enginePreference{}.resolve().path }

func engineLocations(platform, name string) (paths, commands []string) {
	switch platform {
	case "darwin":
		app := map[string]string{"chrome": "Google Chrome", "edge": "Microsoft Edge", "chromium": "Chromium"}[name]
		bundle := filepath.Join(app+".app", "Contents", "MacOS", app)
		paths = append(paths, filepath.Join("/Applications", bundle))
		if home, err := os.UserHomeDir(); err == nil {
			paths = append(paths, filepath.Join(home, "Applications", bundle))
		}
	case "windows":
		rel := map[string]string{"chrome": "Google/Chrome/Application/chrome.exe", "edge": "Microsoft/Edge/Application/msedge.exe", "chromium": "Chromium/Application/chrome.exe"}[name]
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			if base := os.Getenv(env); base != "" {
				paths = append(paths, filepath.Join(base, rel))
			}
		}
		commands = []string{map[string]string{"chrome": "chrome.exe", "edge": "msedge.exe", "chromium": "chromium.exe"}[name]}
	default:
		commands = map[string][]string{
			"chrome":   {"google-chrome", "google-chrome-stable", "chrome", "google-chrome-beta", "google-chrome-unstable"},
			"edge":     {"microsoft-edge", "microsoft-edge-stable"},
			"chromium": {"chromium", "chromium-browser"},
		}[name]
		for _, cmd := range commands {
			for _, dir := range []string{"/usr/bin", "/usr/local/bin", "/snap/bin"} {
				paths = append(paths, filepath.Join(dir, cmd))
			}
		}
	}
	return paths, commands
}

func usableBrowser(path string) bool {
	if !filepath.IsAbs(path) || (runtime.GOOS == "windows" && strings.HasPrefix(path, `\\`)) {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && (runtime.GOOS == "windows" || st.Mode()&0o111 != 0)
}

func findEngine(name string) string {
	paths, commands := engineLocations(runtime.GOOS, name)
	for _, path := range paths {
		if usableBrowser(path) {
			return path
		}
	}
	for _, cmd := range commands {
		if path, err := exec.LookPath(cmd); err == nil && usableBrowser(path) {
			return path
		}
	}
	return ""
}

// InspectPickedBrowser binds explicit local consent to a specific native
// program. A replacement (including an update) requires a fresh selection.
// Never probe the program by launching it or delegate to a shell wrapper.
func InspectPickedBrowser(raw string) (string, string, error) {
	path, err := pickedBrowserPath(raw)
	if err != nil {
		return "", "", err
	}
	invalid := errors.New("choose an installed browser executable")
	f, err := os.Open(path)
	if err != nil {
		return "", "", invalid
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<30 {
		return "", "", invalid
	}
	var header [4]byte
	if _, err := io.ReadFull(f, header[:]); err != nil {
		return "", "", invalid
	}
	valid := string(header[:]) == "\x7fELF"
	switch runtime.GOOS {
	case "darwin":
		switch string(header[:]) {
		case "\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe", "\xca\xfe\xba\xbf":
			valid = true
		default:
			valid = false
		}
	case "windows":
		valid = string(header[:2]) == "MZ"
	}
	if !valid {
		return "", "", invalid
	}
	h := sha256.New()
	h.Write(header[:])
	if n, err := io.Copy(h, io.LimitReader(f, st.Size())); err != nil || n+4 != st.Size() {
		return "", "", invalid
	}
	return path, hex.EncodeToString(h.Sum(nil)), nil
}

func pickedBrowserPath(raw string) (string, error) {
	invalid := errors.New("choose an installed Chrome, Edge or Chromium application")
	if !filepath.IsAbs(raw) || strings.HasPrefix(raw, `\\`) || strings.ContainsAny(raw, "\x00\r\n") {
		return "", invalid
	}
	path := filepath.Clean(raw)
	if runtime.GOOS == "darwin" && strings.HasSuffix(path, ".app") {
		path = filepath.Join(path, "Contents", "MacOS", strings.TrimSuffix(filepath.Base(path), ".app"))
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || !usableBrowser(resolved) {
		return "", invalid
	}
	name := filepath.Base(resolved)
	switch runtime.GOOS {
	case "darwin":
		switch name {
		case "Google Chrome", "Microsoft Edge", "Chromium", "Google Chrome for Testing", "Google Chrome Canary", "Google Chrome Beta":
			if strings.HasSuffix(resolved, "/"+name+".app/Contents/MacOS/"+name) {
				return resolved, nil
			}
		}
	case "windows":
		switch strings.ToLower(name) {
		case "chrome.exe", "msedge.exe", "chromium.exe":
			return resolved, nil
		}
	default:
		switch name {
		case "chrome", "chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "microsoft-edge", "msedge":
			return resolved, nil
		}
	}
	return "", invalid
}
