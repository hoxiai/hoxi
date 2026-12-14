package opencode

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestBrowserOverlay(t *testing.T) {
	raw := `{"model":"test/model","plugin":["existing",["configured",{"enabled":true}]],"permission":{"edit":"ask"}}`
	t.Setenv("OPENCODE_CONFIG_CONTENT", raw)
	t.Setenv("HOXI_CLOUD_TOOLS", "1") // An inherited value cannot opt the host in.
	t.Setenv("HOXI_AUDIO_TOOLS", "true")
	env, cleanup, err := PrepareBrowserPlugin("http://127.0.0.1:9000", "secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	if len(env) != 7 || env[1] != "HOXI_GATEWAY_URL=http://127.0.0.1:9000" || env[2] != "HOXI_BROWSER_URL=http://127.0.0.1:9000" || env[3] != "HOXI_BROWSER_TOKEN=secret" || !strings.HasPrefix(env[4], "HOXI_SANDBOX_ROOT=") || env[5] != "HOXI_CLOUD_TOOLS=0" || env[6] != "HOXI_AUDIO_TOOLS=false" {
		t.Fatalf("unexpected overlay: %v", env)
	}
	var config map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimPrefix(env[0], "OPENCODE_CONFIG_CONTENT=")), &config); err != nil {
		t.Fatal(err)
	}
	var original map[string]json.RawMessage
	_ = json.Unmarshal([]byte(raw), &original)
	for _, key := range []string{"model", "permission"} {
		if !bytes.Equal(config[key], original[key]) {
			t.Fatalf("changed %s", key)
		}
	}
	if string(config["$schema"]) != `"https://opencode.ai/config.json"` {
		t.Fatal("missing schema")
	}
	var plugins []json.RawMessage
	_ = json.Unmarshal(config["plugin"], &plugins)
	if len(plugins) != 4 || string(plugins[0]) != `"existing"` || string(plugins[1]) != `["configured",{"enabled":true}]` {
		t.Fatalf("lost existing plugins: %s", config["plugin"])
	}
	var location string
	_ = json.Unmarshal(plugins[2], &location)
	u, err := url.Parse(location)
	if err != nil || u.Scheme != "file" || filepath.Base(u.Path) != "plugin.mjs" {
		t.Fatalf("invalid plugin location: %s", location)
	}
	data, err := os.ReadFile(u.Path)
	if err != nil || !bytes.Equal(data, browserPlugin) {
		t.Fatalf("embedded asset mismatch: %v", err)
	}
	// The sandbox plugin imports these by relative path; they sit next to it
	// and are not registered as plugins (the count above stays 4).
	for _, name := range []string{"sandbox_route.mjs", "windows_utf8.mjs"} {
		want, _ := sandboxPluginModules.ReadFile(name)
		got, err := os.ReadFile(filepath.Join(filepath.Dir(u.Path), name))
		if err != nil || len(want) == 0 || !bytes.Equal(got, want) {
			t.Fatalf("sandbox plugin module %s was not written next to the plugin: %v", name, err)
		}
	}
	if node, err := exec.LookPath("node"); err == nil {
		script := "import(" + strconv.Quote(fileURL(filepath.Join(filepath.Dir(u.Path), "sandbox-plugin.mjs"))) + ").then(m => process.exit(typeof m.default === 'function' ? 0 : 1))"
		if out, err := exec.Command(node, "--input-type=module", "-e", script).CombinedOutput(); err != nil {
			t.Fatalf("the deployed sandbox plugin does not load: %v\n%s", err, out)
		}
	}
	for path, mode := range map[string]os.FileMode{u.Path: 0600, filepath.Dir(u.Path): 0700} {
		info, err := os.Stat(path)
		if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != mode) {
			t.Fatalf("invalid private permissions: %s %v", path, err)
		}
	}
	if os.Getenv("OPENCODE_CONFIG_CONTENT") != raw {
		t.Fatal("mutated process environment")
	}
	cleanup()
	cleanup()
	if _, err := os.Stat(filepath.Dir(u.Path)); !os.IsNotExist(err) {
		t.Fatalf("cleanup did not remove overlay: %v", err)
	}
}

func TestBrowserOverlayInvalidConfig(t *testing.T) {
	for _, raw := range []string{"", "null", "[]", `"text"`, "true", "1", "{", `{} {}`, `{"plugin":null}`, `{"plugin":{}}`, `{"plugin":"x"}`} {
		t.Run(raw, func(t *testing.T) {
			t.Setenv("OPENCODE_CONFIG_CONTENT", raw)
			if _, cleanup, err := PrepareBrowserPlugin("http://127.0.0.1:9000", "secret", nil); err == nil {
				cleanup()
				t.Fatal("accepted malformed config")
			}
		})
	}
}

func TestBrowserOverlayWithoutConfig(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_OFFLINE", "0")
	EnableCloudTools()
	t.Cleanup(func() { cloudToolsRegistered.Store(false) })
	old, exists := os.LookupEnv("OPENCODE_CONFIG_CONTENT")
	_ = os.Unsetenv("OPENCODE_CONFIG_CONTENT")
	t.Cleanup(func() {
		if exists {
			_ = os.Setenv("OPENCODE_CONFIG_CONTENT", old)
		} else {
			_ = os.Unsetenv("OPENCODE_CONFIG_CONTENT")
		}
	})
	for _, raw := range []string{"", "{}", `{"plugin":[]}`} {
		if raw != "" {
			_ = os.Setenv("OPENCODE_CONFIG_CONTENT", raw)
		}
		env, cleanup, err := PrepareBrowserPlugin("http://127.0.0.1:9000", "secret", nil)
		if err != nil || len(env) != 7 || env[5] != "HOXI_CLOUD_TOOLS=1" {
			t.Fatalf("valid empty config rejected: %v", err)
		}
		cleanup()
	}
	t.Setenv("HOXI_OFFLINE", "1")
	env, cleanup, err := PrepareBrowserPlugin("http://127.0.0.1:9000", "secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if env[5] != "HOXI_CLOUD_TOOLS=0" {
		t.Fatal("offline overlay exposed cloud tools")
	}
}

func TestBrowserOverlayInvalidRuntime(t *testing.T) {
	for _, input := range [][2]string{{"", "secret"}, {"file:///tmp", "secret"}, {"http://localhost?x=1", "secret"}, {"http://localhost", ""}} {
		if _, cleanup, err := PrepareBrowserPlugin(input[0], input[1], nil); err == nil {
			cleanup()
			t.Fatal("accepted invalid runtime settings")
		}
	}
}

func TestFileURLWindowsAndUnixPaths(t *testing.T) {
	if got := fileURL(`C:\Users\Alice\AppData\Local\Temp\plugin.mjs`); got != "file:///C:/Users/Alice/AppData/Local/Temp/plugin.mjs" {
		t.Fatalf("Windows fileURL = %q, want file:///C:/Users/Alice/AppData/Local/Temp/plugin.mjs", got)
	}
	if got := fileURL("/tmp/hoxi-opencode-plugin/plugin.mjs"); got != "file:///tmp/hoxi-opencode-plugin/plugin.mjs" {
		t.Fatalf("Unix fileURL = %q, want file:///tmp/hoxi-opencode-plugin/plugin.mjs", got)
	}
}
