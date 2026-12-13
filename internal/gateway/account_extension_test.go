package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi-agent/agent"
	"github.com/hoxiai/hoxi/internal/auth"
)

func TestStandaloneAccountRoutesStayLocalAndDisabled(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)
	t.Setenv("HOXI_OFFLINE", "0")
	// Opening a corrupt token file would move it aside. The standalone host
	// must not even attempt to load this store.
	path := filepath.Join(home, "auth.json")
	if err := os.WriteFile(path, []byte("{bad"), 0600); err != nil {
		t.Fatal(err)
	}
	g := New(0, "test", t.TempDir(), nil, nil)
	t.Cleanup(g.CloseBrowser)
	if g.AuthService() != nil || g.cloudToolsAvailable() || g.HandleAuthCallback(t.Context(), "hoxi://auth-callback?state=s&handoff=h") == nil {
		t.Fatal("standalone gateway initialized account services")
	}
	if _, err := g.invokeNativeHostTool(t.Context(), agent.ToolContext{}, "hoxi_tools", json.RawMessage(`{"action":"discover"}`)); err == nil {
		t.Fatal("native tool invoked without extension")
	}
	for _, route := range []string{
		"auth", "auth/status", "auth/start", "auth/logout", "auth/member", "auth/checkin", "auth/mcp-token", "auth/unknown",
		"provider/official", "provider/official/models", "provider/official/connect", "provider/official/other",
		"tools", "tools/discover", "tools/inspect", "tools/run", "tools/run/next",
	} {
		for _, method := range []string{"GET", "POST"} {
			r := localRequest(method, "/api/hoxi/"+route, strings.NewReader(`{}`))
			r.Header.Set("Content-Type", "application/json")
			local := httptest.NewRecorder()
			g.ServeHTTP(local, r)
			remote := httptest.NewRecorder()
			g.mux.ServeHTTP(remote, WithRemoteSource(r, remoteSourceRelay))
			if local.Code != 404 || remote.Code != 403 {
				t.Fatalf("%s %s: local=%d remote=%d", method, route, local.Code, remote.Code)
			}
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "{bad" {
		t.Fatal("standalone host touched the account store")
	}
}

func TestCloudBridgeDispatchRequiresExtensionAndOnlineMode(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_OFFLINE", "0")
	g := &Gateway{mux: http.NewServeMux()}
	g.reserveAccountRoutes()
	var calls int
	g.BindDesktopAccount(auth.NewService(nil), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/api/hoxi/tools/inspect" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected tool request")
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	}))
	invoke := func(action string) error {
		raw, _ := json.Marshal(map[string]string{"action": action})
		_, err := g.invokeNativeHostTool(t.Context(), agent.ToolContext{}, "hoxi_tools", raw)
		return err
	}
	if invoke("inspect") == nil {
		t.Fatal("agent bridge accepted an uninitialized credential")
	}
	g.browserAgentToken = "agent"
	for _, headers := range [][]string{nil, {"Bearer boot"}, {"Bearer agent", "Bearer other"}} {
		r := localRequest("POST", "/api/hoxi/tools/run", strings.NewReader("{}"))
		r.Header["Authorization"] = headers
		w := httptest.NewRecorder()
		g.mux.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("untrusted tool request returned %d", w.Code)
		}
	}
	if invoke("inspect") != nil || invoke("inspect/../run") == nil || invoke("run") == nil {
		t.Fatal("unexpected native action dispatch")
	}
	t.Setenv("HOXI_OFFLINE", "1")
	if invoke("inspect") == nil || calls != 1 {
		t.Fatal("unexpected call through disabled or invalid tool")
	}
}
