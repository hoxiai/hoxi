package gateway

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

func TestStandaloneIntakeDisabled(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	const token = "hqa_0123456789abcdef0123456789abcdef"
	// Loading this v1 ledger would settle the running task and advertise the link.
	ledger := []byte(`{"version":1,"links":{"old":{"id":"old","token":"` + token + `","enabled":true}},"tasks":{"old":{"id":"old","status":"running"}}}`)
	store := hoxipaths.IntakeStorePath()
	if err := os.WriteFile(store, ledger, 0600); err != nil {
		t.Fatal(err)
	}
	dist := fstest.MapFS{"index.html": {Data: []byte("desktop")}, "assets/test.js": {Data: []byte("asset")}}
	g := New(0, "test", t.TempDir(), dist, nil)
	t.Cleanup(g.CloseBrowser)
	g.SetGatewayToken("desktop")
	if len(g.ActiveIntakeTokenHashes()) != 0 {
		t.Fatal("standalone gateway advertised legacy links")
	}
	for _, route := range []string{
		"/qa/" + token, "/qa/invalid", "/api/hoxi/intake", "/api/hoxi/intake/links", "/api/hoxi/intake/tasks",
		"/api/hoxi/intake/tasks/approve", "/api/hoxi/intake/tasks/status", "/api/hoxi/intake/portal/info",
		"/api/hoxi/intake/portal/stream", "/api/hoxi/intake/portal/tasks", "/api/hoxi/intake/portal/attachments/old",
		"/api/hoxi/intake/unknown", "/api/hoxi/intake%2Fportal/info",
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			for name, serve := range map[string]http.HandlerFunc{
				"local": g.ServeHTTP, "lan": g.ServeLANRequest, "ingress": g.ServeIngressRequest,
				"relay": g.ServeIntakeRelayRequest, "tunnel": g.serveTunnelRequest,
			} {
				r := localRequest(method, route, strings.NewReader(`{}`))
				r.RemoteAddr = "127.0.0.1:5454"
				r.Header.Set(gatewayTokenHeader, "desktop")
				r.Header.Set("X-Hoxi-Intake-Token", token)
				if g.IsIntakePublicSurfaceRequest(r) {
					t.Fatal("absent QA portal claimed a route")
				}
				rec := httptest.NewRecorder()
				serve(rec, r)
				if name == "local" && rec.Code != 404 || name != "local" && rec.Code != 401 && rec.Code != 403 {
					t.Fatalf("%s %s %s: %d", name, method, route, rec.Code)
				}
			}
		}
	}
	if g.IsIntakePublicSurfaceRequest(localRequest("GET", "/assets/test.js", nil)) {
		t.Fatal("shared assets exposed without a portal")
	}
	if data, err := os.ReadFile(store); err != nil || !bytes.Equal(data, ledger) {
		t.Fatal("standalone startup or a request modified the legacy QA store")
	}
	if backups, err := filepath.Glob(store + ".corrupt-*"); err != nil || len(backups) != 0 {
		t.Fatal("unexpected ledger backup")
	}
}
