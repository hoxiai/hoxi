package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/computer"
	"github.com/hoxiai/hoxi/internal/runner"
)

type gatewayBadgeBackend struct {
	mu       sync.Mutex
	apps     []computer.App
	badges   map[int]string
	snapshot computer.Snapshot
	lastAct  computer.Action
}

func (b *gatewayBadgeBackend) Permissions(context.Context, string) (computer.Permissions, error) {
	return computer.Permissions{Supported: true, Accessibility: true, ScreenRecording: true}, nil
}

func (b *gatewayBadgeBackend) Apps(context.Context) ([]computer.App, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]computer.App, len(b.apps))
	copy(out, b.apps)
	for i := range out {
		out[i].Badge = b.badges[out[i].PID]
	}
	return out, nil
}

func (b *gatewayBadgeBackend) AppBadge(_ context.Context, app computer.App) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.badges[app.PID]
}

func (b *gatewayBadgeBackend) Inspect(context.Context, computer.App, string, bool) (computer.Snapshot, error) {
	return b.snapshot, nil
}

func (b *gatewayBadgeBackend) Input(_ context.Context, _ computer.App, _ computer.Window, a computer.Action) error {
	b.mu.Lock()
	b.lastAct = a
	b.mu.Unlock()
	return nil
}

func (b *gatewayBadgeBackend) setBadge(pid int, badge string) {
	b.mu.Lock()
	b.badges[pid] = badge
	b.mu.Unlock()
}

func TestComputerBadgesSnapshotWatchAndPasteRoutes(t *testing.T) {
	wechat := computer.App{ID: "801:1", PID: 801, Name: "WeChat", BundleID: "com.tencent.xinWeChat", Path: "/Applications/WeChat.app/Contents/MacOS/WeChat", Started: "1"}
	term := computer.App{ID: "802:1", PID: 802, Name: "Terminal", BundleID: "com.apple.Terminal", Path: "/System/Applications/Utilities/Terminal.app/Contents/MacOS/Terminal", Started: "1"}
	win := computer.Window{ID: "w1", Title: "WeChat", Bounds: computer.Rect{X: 0, Y: 0, Width: 800, Height: 600}}

	be := &gatewayBadgeBackend{
		apps:     []computer.App{wechat, term},
		badges:   map[int]string{801: "2", 802: "9"},
		snapshot: computer.Snapshot{App: wechat, Windows: []computer.Window{win}, WindowID: "w1", ElementsComplete: true},
	}
	compSvc := computer.NewWithBackend(be)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	t.Setenv("HOXI_SESSION_STORE_DIR", t.TempDir())
	rootDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gw := New(0, "", rootDir, nil, nil)
	t.Cleanup(gw.CloseBrowser)
	gw.computer = compSvc
	gw.SetWSBaseURL("ws://127.0.0.1:5400")
	gw.uiOrigins = map[string]bool{"http://127.0.0.1:5400": true}
	gw.SetComputerAgentToken("test-computer-agent-token")
	sid := "ses_badge_gw_1"
	if err := gw.runner.Store().Put(runner.SessionRecord{
		ID:           sid,
		Runtime:      string(runner.RuntimeNative),
		Mode:         "build",
		ProjectDir:   rootDir,
		WorktreePath: rootDir,
	}); err != nil {
		t.Fatal(err)
	}
	mux := gw

	// 1. Desktop UI GET /api/hoxi/computer/badges returns only non-blocked WeChat badge.
	req := httptest.NewRequest(http.MethodGet, "/api/hoxi/computer/badges", nil)
	req.Host = "127.0.0.1:5400"
	req.Header.Set("Origin", "http://127.0.0.1:5400")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /badges status=%d body=%s", w.Code, w.Body.String())
	}
	var badgeResp struct {
		Badges []computer.BadgeSnapshot `json:"badges"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &badgeResp); err != nil {
		t.Fatal(err)
	}
	if len(badgeResp.Badges) != 1 || badgeResp.Badges[0].Name != "WeChat" || badgeResp.Badges[0].Badge != "2" {
		t.Fatalf("unexpected badges response: %+v", badgeResp.Badges)
	}

	// 2. Agent token is forbidden from calling /badges directly (desktop UI only).
	agentReq := httptest.NewRequest(http.MethodGet, "/api/hoxi/computer/badges", nil)
	agentReq.Host = "127.0.0.1:5400"
	agentReq.Header.Set("X-Hoxi-Agent", "true")
	agentReq.Header.Set("Authorization", "Bearer test-computer-agent-token")
	aw := httptest.NewRecorder()
	mux.ServeHTTP(aw, agentReq)
	if aw.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for agent GET /badges, got %d", aw.Code)
	}

	// 3. SSE /api/hoxi/computer/badges/watch streams snapshot + live badge update.
	srv := httptest.NewServer(mux)
	defer srv.Close()
	gw.originMu.Lock()
	gw.uiOrigins[srv.URL] = true
	gw.originMu.Unlock()
	sseCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	sseReq, err := http.NewRequestWithContext(sseCtx, http.MethodGet, srv.URL+"/api/hoxi/computer/badges/watch?app=WeChat&intervalMs=500", nil)
	if err != nil {
		t.Fatal(err)
	}
	sseReq.Header.Set("X-Hoxi-Computer", "true")
	sseReq.Header.Set("Sec-Fetch-Site", "same-origin")
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("SSE /badges/watch status=%d", sseResp.StatusCode)
	}
	go func() {
		time.Sleep(250 * time.Millisecond)
		be.setBadge(801, "5")
	}()
	scanner := bufio.NewScanner(sseResp.Body)
	sawSnapshot, sawBadgeEvent := false, false
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: snapshot") {
			sawSnapshot = true
		}
		if strings.HasPrefix(line, "data: ") && strings.Contains(line, `"badge":"5"`) && strings.Contains(line, `"previousBadge":"2"`) {
			sawBadgeEvent = true
			cancel()
			break
		}
	}
	if !sawSnapshot || !sawBadgeEvent {
		t.Fatalf("SSE stream incomplete: sawSnapshot=%v sawBadgeEvent=%v", sawSnapshot, sawBadgeEvent)
	}

	// 3b. Grant-free read-only badge_changed wait via POST /api/hoxi/computer/action with explicit app.
	doAgentAction := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/hoxi/computer/action?sessionID="+sid+"&directory="+rootDir, strings.NewReader(body))
		r.Host = "127.0.0.1:5400"
		r.Header.Set("X-Hoxi-Agent", "true")
		r.Header.Set("Authorization", "Bearer test-computer-agent-token")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec
	}
	// Blocked app must still fail closed with 403.
	if rec := doAgentAction(`{"action":"wait","app":"Terminal","seconds":1,"condition":{"kind":"badge_changed"}}`); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for grant-free badge_changed wait on blocked Terminal, got %d body=%s", rec.Code, rec.Body.String())
	}
	// Screenshot=true without grant must fail closed with 409 (no screenshot without grant).
	if rec := doAgentAction(`{"action":"wait","app":"com.tencent.xinWeChat","seconds":1,"screenshot":true,"condition":{"kind":"badge_changed"}}`); rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for ungranted badge_changed wait with screenshot=true, got %d body=%s", rec.Code, rec.Body.String())
	}
	// Zero-screenshot badge_changed wait with explicit app succeeds without any grant.
	go func() {
		time.Sleep(120 * time.Millisecond)
		be.setBadge(801, "6")
	}()
	if rec := doAgentAction(`{"action":"wait","app":"com.tencent.xinWeChat","seconds":3,"condition":{"kind":"badge_changed"}}`); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for grant-free badge_changed wait, got %d body=%s", rec.Code, rec.Body.String())
	} else if !strings.Contains(rec.Body.String(), `"conditionStatus":"matched"`) || !strings.Contains(rec.Body.String(), `"badge":"6"`) {
		t.Fatalf("unexpected grant-free badge_changed wait body: %s", rec.Body.String())
	}

	// 4. Authorize WeChat and verify action='wait' badge_changed + action='type' imagePath via gateway.
	scope := computer.Scope{SessionID: sid, Directory: rootDir}
	if _, err := compSvc.Authorize(context.Background(), scope, wechat.ID); err != nil {
		t.Fatal(err)
	}
	compSvc.SetAutoApprove(scope, true)

	// Paste/imagePath on non-type action returns 400.
	badAction := func(body string) int {
		r := httptest.NewRequest(http.MethodPost, "/api/hoxi/computer/action?sessionID="+sid+"&directory="+rootDir, strings.NewReader(body))
		r.Host = "127.0.0.1:5400"
		r.Header.Set("X-Hoxi-Agent", "true")
		r.Header.Set("Authorization", "Bearer test-computer-agent-token")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec.Code
	}
	if code := badAction(`{"action":"click","paste":true}`); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for paste on click, got %d", code)
	}
	if code := badAction(`{"action":"click","imagePath":"pic.png"}`); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for imagePath on click, got %d", code)
	}

	// Valid imagePath paste inside workspace dispatches cleanly with resolved path.
	imgPath := filepath.Join(rootDir, "clip.png")
	if err := os.WriteFile(imgPath, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 1}, 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := compSvc.Observe(context.Background(), scope, "w1", false)
	if err != nil {
		t.Fatal(err)
	}
	pasteBody, _ := json.Marshal(map[string]any{
		"action":        "type",
		"observationID": snap.ObservationID,
		"windowID":      "w1",
		"x":             100,
		"y":             100,
		"imagePath":     "clip.png",
	})
	if code := badAction(string(pasteBody)); code != http.StatusOK {
		t.Fatalf("expected 200 for workspace imagePath paste, got %d", code)
	}
	be.mu.Lock()
	gotImg := be.lastAct.ImagePath
	gotPaste := be.lastAct.Paste
	be.mu.Unlock()
	wantImg, _ := filepath.EvalSymlinks(imgPath)
	if !gotPaste || gotImg != wantImg {
		t.Fatalf("dispatched paste=(%v, %q), want (true, %q)", gotPaste, gotImg, wantImg)
	}
}
