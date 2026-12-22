package gateway

import (
	"github.com/hoxiai/hoxi/internal/computer"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestComputerGatewayRejectsUntrustedOriginsAndAgentGrants(t *testing.T) {
	g := &Gateway{computer: computer.New()}
	g.SetComputerAgentToken("secret")
	for _, path := range []string{"permissions", "apps", "active", "state", "grant", "revoke", "pause", "stop", "action", "background-only", "grounding", "virtual-desktop"} {
		request := httptest.NewRequest("POST", "http://127.0.0.1/api/hoxi/computer/"+path, strings.NewReader(`{}`))
		request.Header.Set("Origin", "https://evil.example")
		w := httptest.NewRecorder()
		g.handleComputer(w, request)
		if w.Code != 403 {
			t.Fatal(path, "accepted hostile origin", w.Code)
		}
	}
	for _, path := range []string{"permissions", "apps", "active", "grant", "pause", "stop", "background-only", "grounding", "virtual-desktop"} {
		request := httptest.NewRequest("POST", "http://127.0.0.1/api/hoxi/computer/"+path, strings.NewReader(`{}`))
		request.Header.Set("X-Hoxi-Agent", "true")
		request.Header.Set("Authorization", "Bearer secret")
		w := httptest.NewRecorder()
		g.handleComputer(w, request)
		if w.Code != 403 {
			t.Fatal("agent changed UI permissions", path, w.Code)
		}
	}
	for _, headers := range []map[string]string{{"X-Hoxi-Agent": "true", "Authorization": "Bearer wrong"}, {"X-Hoxi-Agent": "true", "Authorization": "Bearer secret", "Origin": "wails://wails"}, {"X-Hoxi-Agent": "true", "Authorization": "Bearer secret", "Sec-Fetch-Site": "same-origin"}} {
		request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/hoxi/computer/action", strings.NewReader(`{}`))
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		w := httptest.NewRecorder()
		g.handleComputer(w, request)
		if w.Code != 403 {
			t.Fatal("computer privilege escalation accepted", w.Code)
		}
	}

	g.uiOrigins = map[string]bool{
		"http://127.0.0.1:5420":         true,
		"http://localhost:5421":         true,
		"wails://wails.localhost:34115": true,
	}
	checkCaller := func(host, origin, site string, want bool) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "http://"+host+"/api/hoxi/computer/permissions", nil)
		r.Host = host
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		r.Header.Set("X-Hoxi-Computer", "true")
		if site != "" {
			r.Header.Set("Sec-Fetch-Site", site)
		}
		agent, err := g.computerCaller(r)
		if (err == nil) != want || agent {
			t.Fatalf("host=%s origin=%s site=%s: agent=%v err=%v, want=%v", host, origin, site, agent, err, want)
		}
	}
	checkCaller("wails.localhost", "", "", true)
	checkCaller("wails.localhost:34115", "", "", true)
	checkCaller("wails.localhost:34115", "wails://wails.localhost:34115", "", true)
	checkCaller("127.0.0.1:5420", "", "same-origin", true)
	checkCaller("localhost:5421", "", "same-origin", true)
	checkCaller("127.0.0.1:5420", "http://localhost:5421", "", true)
	checkCaller("127.0.0.1:5420", "", "", false)
	checkCaller("127.0.0.1:9999", "", "same-origin", false)
}

func TestComputerGroundingRouteValidationAndPersistence(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	g := &Gateway{computer: computer.New()}
	g.uiOrigins = map[string]bool{
		"http://127.0.0.1:5420": true,
	}

	// Reject "auto" provider on PUT.
	reqBad := httptest.NewRequest(http.MethodPut, "http://127.0.0.1:5420/api/hoxi/computer/grounding",
		strings.NewReader(`{"enabled":true,"providerID":"auto","modelID":"qwen-vl","refine":true}`))
	reqBad.Header.Set("Origin", "http://127.0.0.1:5420")
	wBad := httptest.NewRecorder()
	g.handleComputer(wBad, reqBad)
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for auto grounding provider, got %d: %s", wBad.Code, wBad.Body.String())
	}

	// Persist explicit provider/model on PUT and read back via GET.
	reqOK := httptest.NewRequest(http.MethodPut, "http://127.0.0.1:5420/api/hoxi/computer/grounding",
		strings.NewReader(`{"enabled":true,"providerID":"dashscope","modelID":"qwen2.5-vl-72b","refine":true}`))
	reqOK.Header.Set("Origin", "http://127.0.0.1:5420")
	wOK := httptest.NewRecorder()
	g.handleComputer(wOK, reqOK)
	if wOK.Code != http.StatusOK || !strings.Contains(wOK.Body.String(), `"qwen2.5-vl-72b"`) {
		t.Fatalf("expected 200 saving grounding config, got %d: %s", wOK.Code, wOK.Body.String())
	}

	reqGet := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:5420/api/hoxi/computer/grounding", nil)
	reqGet.Header.Set("Origin", "http://127.0.0.1:5420")
	wGet := httptest.NewRecorder()
	g.handleComputer(wGet, reqGet)
	if wGet.Code != http.StatusOK || !strings.Contains(wGet.Body.String(), `"dashscope"`) {
		t.Fatalf("expected 200 reading grounding config, got %d: %s", wGet.Code, wGet.Body.String())
	}

	// Virtual desktop GET status returns JSON and POST rejects unknown actions.
	reqVD := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:5420/api/hoxi/computer/virtual-desktop", nil)
	reqVD.Header.Set("Origin", "http://127.0.0.1:5420")
	wVD := httptest.NewRecorder()
	g.handleComputer(wVD, reqVD)
	if wVD.Code != http.StatusOK || !strings.Contains(wVD.Body.String(), `"virtualDesktop"`) {
		t.Fatalf("expected 200 reading virtual desktop status, got %d: %s", wVD.Code, wVD.Body.String())
	}

	reqVDBad := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:5420/api/hoxi/computer/virtual-desktop",
		strings.NewReader(`{"action":"invalid-op"}`))
	reqVDBad.Header.Set("Origin", "http://127.0.0.1:5420")
	wVDBad := httptest.NewRecorder()
	g.handleComputer(wVDBad, reqVDBad)
	if wVDBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid virtual desktop action, got %d: %s", wVDBad.Code, wVDBad.Body.String())
	}
}
