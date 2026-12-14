package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hoxiai/hoxi/internal/overlay"
)

func TestDesktopOverlayCapabilitiesLocalAndRemoteDenied(t *testing.T) {
	gw := New(0, "test-pass", t.TempDir(), nil, nil)

	// Without an attached desktop manager (headless), local GET returns supported:false.
	req := httptest.NewRequest(http.MethodGet, "/api/hoxi/desktop/overlays/capabilities", nil)
	req.Host = "127.0.0.1:5410"
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var caps overlay.Capabilities
	if err := json.Unmarshal(rec.Body.Bytes(), &caps); err != nil {
		t.Fatalf("decode capabilities: %v", err)
	}
	if caps.Supported {
		t.Fatalf("expected supported=false when no desktop overlay manager attached")
	}

	// Remote controllers must always be rejected with 403.
	remoteReq := httptest.NewRequest(http.MethodGet, "/api/hoxi/desktop/overlays/capabilities", nil)
	remoteRec := httptest.NewRecorder()
	gw.serveRemoteRequest(remoteRec, remoteReq, remoteSourceTunnel)
	if remoteRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for remote overlay capabilities, got %d", remoteRec.Code)
	}
}
