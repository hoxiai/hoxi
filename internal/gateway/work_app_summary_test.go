package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/runner"
)

// The host tests the wire boundary only. The extension owns creation,
// app-scoped session matching, idempotency and rollback tests.
type summaryExtension struct {
	Extension
	items  []WorkAppRegistryEntry
	err    error
	status int
	calls  int
	appID  string
	input  RemoteAppSessionRequest
}

func (s *summaryExtension) Close()               {}
func (s *summaryExtension) ForgetSession(string) {}
func (s *summaryExtension) ListWorkAppRegistryEntries() ([]WorkAppRegistryEntry, error) {
	s.calls++
	return s.items, s.err
}
func (s *summaryExtension) ListRemoteAppOverview() ([]WorkAppOverviewEntry, error) {
	s.calls++
	return nil, s.err
}
func (s *summaryExtension) ListRemoteAppSessions(appID string) (RemoteAppSessions, int) {
	s.calls++
	s.appID = appID
	return RemoteAppSessions{Items: []runner.SessionInfo{}, Statuses: map[string]string{}, PendingApprovals: map[string]int{}}, s.status
}
func (s *summaryExtension) CreateRemoteAppSession(_ context.Context, appID string, input RemoteAppSessionRequest) (runner.SessionInfo, int) {
	s.calls++
	s.appID, s.input = appID, input
	return runner.SessionInfo{ID: "ses_demo"}, s.status
}

func TestWorkAppRegistryEntryRemoteContract(t *testing.T) {
	g := New(0, "test", t.TempDir(), nil, nil)
	g.SetGatewayToken("desktop")
	t.Cleanup(g.CloseBrowser)
	for _, tc := range []struct {
		ext  Extension
		code int
		json string
	}{
		{nil, 501, ""},
		{&summaryExtension{}, 200, `{"items":[]}`},
		{&summaryExtension{items: []WorkAppRegistryEntry{{ID: "demo", Name: "Demo", Status: "installed"}}}, 200, `{"items":[{"id":"demo","name":"Demo","status":"installed"}]}`},
		{&summaryExtension{err: errors.New("private store path")}, 503, ""},
	} {
		g.extensions = nil
		if tc.ext != nil {
			g.extensions = []Extension{tc.ext}
		}
		w := httptest.NewRecorder()
		g.serveTunnelRequest(w, localRequest(http.MethodGet, workAppRegistryPath, nil))
		if w.Code != tc.code || (tc.json != "" && w.Body.String() != tc.json+"\n") || strings.Contains(w.Body.String(), "private") {
			t.Fatalf("response %d: %s", w.Code, w.Body.String())
		}
	}
}

func TestWorkPackageSessionsRemoteContract(t *testing.T) {
	g := New(0, "test", t.TempDir(), nil, nil)
	g.SetGatewayToken("desktop")
	t.Cleanup(g.CloseBrowser)
	const path = workPackageSessionsPrefix + "demo"
	for _, tc := range []struct{ method, path string }{
		{"GET", workAppRegistryPath}, {"GET", workAppOverviewPath}, {"GET", path}, {"POST", path},
	} {
		w := httptest.NewRecorder()
		g.serveTunnelRequest(w, localRequest(tc.method, tc.path, strings.NewReader(`{}`)))
		if w.Code != http.StatusNotImplemented || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("no extension: %s %s: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
	ext := &summaryExtension{status: http.StatusOK}
	g.extensions = []Extension{ext}
	for _, tc := range []struct{ method, path string }{
		{"GET", workAppRegistryPath}, {"GET", workAppOverviewPath}, {"GET", path}, {"POST", path},
	} {
		r := localRequest(tc.method, tc.path, strings.NewReader(`{}`))
		r.Header.Set("X-Hoxi-Remote-Source", "lan")
		r.Header.Set("X-Hoxi-Token", "desktop")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("unpaired %s %s: %d", tc.method, tc.path, w.Code)
		}
		w = httptest.NewRecorder()
		g.serveTunnelRequest(w, localRequest(tc.method, tc.path+"?storeId=x", nil))
		if w.Code != http.StatusForbidden {
			t.Fatalf("query on %s %s: %d", tc.method, tc.path, w.Code)
		}
	}
	for _, tc := range []struct{ method, path, body string }{
		{"GET", path + "/child", ""}, {"DELETE", path, ""}, {"POST", workAppOverviewPath, "{}"},
		{"POST", path + "%2Fchild", "{}"}, {"POST", workPackageSessionsPrefix + "versions", "{}"},
		{"POST", path, `{"directory":"/tmp"}`}, {"POST", path, `{"storeId":"store_1"}`},
		{"POST", path, `{"sandboxMode":"unattended"}`}, {"POST", path, `{"commandSandbox":false}`},
		{"POST", path, `{not-json`}, {"POST", path, `{} {}`}, {"POST", path, `null`},
		{"POST", path, `{"clientRequestId":"conflicting"}`},
	} {
		r := localRequest(tc.method, tc.path, strings.NewReader(tc.body))
		r.Header.Set("X-Idempotency-Key", "req_1")
		w := httptest.NewRecorder()
		g.serveTunnelRequest(w, r)
		if w.Code != http.StatusBadRequest && w.Code != http.StatusForbidden {
			t.Fatalf("invalid request %s %s %q: %d", tc.method, tc.path, tc.body, w.Code)
		}
	}
	w := httptest.NewRecorder()
	g.serveTunnelRequest(w, localRequest(http.MethodPost, path, strings.NewReader(`{"title":"`+strings.Repeat("x", maxWorkPackageSessionBodyBytes)+`"}`)))
	if w.Code != http.StatusRequestEntityTooLarge || ext.calls != 0 {
		t.Fatalf("oversize response %d, extension calls before admission: %d", w.Code, ext.calls)
	}
	r := localRequest(http.MethodPost, path, strings.NewReader(`{}`))
	r.Header.Add("X-Idempotency-Key", "first")
	r.Header.Add("X-Idempotency-Key", "second")
	w = httptest.NewRecorder()
	g.serveTunnelRequest(w, r)
	if w.Code != http.StatusBadRequest || ext.calls != 0 {
		t.Fatalf("ambiguous idempotency headers: %d, extension calls: %d", w.Code, ext.calls)
	}
	for _, status := range []int{200, 404, 503} {
		ext.status = status
		w := httptest.NewRecorder()
		g.serveTunnelRequest(w, localRequest(http.MethodGet, path, nil))
		if w.Code != status || ext.appID != "demo" {
			t.Fatalf("list status: %d, appID=%q", w.Code, ext.appID)
		}
	}
}

func TestWorkAppOverviewAndCreateSessionRemoteContract(t *testing.T) {
	g := New(0, "test", t.TempDir(), nil, nil)
	g.SetGatewayToken("desktop")
	t.Cleanup(g.CloseBrowser)
	ext := &summaryExtension{status: http.StatusOK}
	g.extensions = []Extension{ext}
	w := httptest.NewRecorder()
	g.serveTunnelRequest(w, localRequest(http.MethodGet, workAppOverviewPath, nil))
	if w.Code != 200 || w.Body.String() != "{\"items\":[]}\n" {
		t.Fatalf("overview: %d %s", w.Code, w.Body)
	}
	ext.err = errors.New("private workspace")
	w = httptest.NewRecorder()
	g.serveTunnelRequest(w, localRequest(http.MethodGet, workAppOverviewPath, nil))
	if w.Code != 503 || strings.Contains(w.Body.String(), "private") {
		t.Fatalf("overview failure: %d %s", w.Code, w.Body)
	}
	for _, tc := range []struct{ status, want int }{{200, 200}, {404, 404}, {409, 409}, {408, 408}, {503, 503}, {302, 503}, {0, 503}} {
		ext.status = tc.status
		r := localRequest(http.MethodPost, workPackageSessionsPrefix+"demo", strings.NewReader(`{"title":"Task","runtime":"opencode","providerID":"p","modelID":"m","accountRef":" acct_0123456789abcdef "}`))
		r.Header.Set("X-Idempotency-Key", "req_1")
		w := httptest.NewRecorder()
		g.serveTunnelRequest(w, r)
		want := RemoteAppSessionRequest{Title: "Task", Runtime: "native", ProviderID: "p", ModelID: "m", ClientRequestID: "req_1", AccountRef: "acct_0123456789abcdef"}
		if w.Code != tc.want || ext.appID != "demo" || ext.input != want {
			t.Fatalf("create status=%d input=%+v app=%q: %s", w.Code, ext.input, ext.appID, w.Body)
		}
		if tc.want == 200 {
			var info runner.SessionInfo
			if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil || info.ID != "ses_demo" {
				t.Fatalf("invalid response: %s", w.Body)
			}
		} else if strings.Contains(w.Body.String(), "ses_demo") {
			t.Fatalf("failed creation leaked result: %s", w.Body)
		}
	}
}
