package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestResolveSafeUploadFiles(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()

	writeFile := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeFile(filepath.Join(ws, "docs", "hello.txt"), "hello world")
	writeFile(filepath.Join(ws, "assets", "pic.png"), "fakepng")
	writeFile(filepath.Join(ws, ".env"), "SECRET=1")
	writeFile(filepath.Join(ws, ".env.local"), "SECRET=2")
	writeFile(filepath.Join(ws, ".git", "config"), "[core]")
	writeFile(filepath.Join(ws, ".hoxi", "settings.json"), "{}")
	writeFile(filepath.Join(ws, "hoxi.json"), "{}")
	writeFile(filepath.Join(ws, "certs", "server.pem"), "PEM")
	writeFile(filepath.Join(ws, "keys", "api.key"), "KEY")
	writeFile(filepath.Join(ws, "my_credentials.json"), "{}")
	writeFile(filepath.Join(outside, "escape.txt"), "outside")

	linkOutside := filepath.Join(ws, "link-out.txt")
	if err := os.Symlink(filepath.Join(outside, "escape.txt"), linkOutside); err != nil {
		t.Fatal(err)
	}
	linkEnv := filepath.Join(ws, "link-env.txt")
	if err := os.Symlink(filepath.Join(ws, ".env"), linkEnv); err != nil {
		t.Fatal(err)
	}

	// Valid workspace-relative files succeed.
	resolved, rels, err := resolveSafeUploadFiles(ws, []string{"docs/hello.txt", "./assets/pic.png"})
	if err != nil {
		t.Fatalf("resolveSafeUploadFiles valid failed: %v", err)
	}
	if len(resolved) != 2 || len(rels) != 2 {
		t.Fatalf("expected 2 resolved files, got abs=%v rel=%v", resolved, rels)
	}

	// Blocked paths must all fail closed.
	blocked := [][]string{
		{},
		{""},
		{"../escape.txt"},
		{filepath.Join(ws, "docs", "hello.txt")}, // absolute path rejected
		{"link-out.txt"},
		{"link-env.txt"},
		{".env"},
		{".env.local"},
		{".git/config"},
		{".hoxi/settings.json"},
		{"hoxi.json"},
		{"certs/server.pem"},
		{"keys/api.key"},
		{"my_credentials.json"},
		{"docs"},
		{"does-not-exist.txt"},
	}
	for _, tc := range blocked {
		if got, _, err := resolveSafeUploadFiles(ws, tc); err == nil {
			t.Errorf("expected rejection for %v, got %v", tc, got)
		}
	}
}

func TestWave2ChromeUploadAndClosedShadowDOM(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") == "" {
		t.Skip("set HOXI_BROWSER_TEST=1 to run real Chrome integration tests")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "1")
	t.Setenv("HOXI_HOME", t.TempDir())

	pageHTML := `<!doctype html><html><body>
		<h1 id="title">Wave 2 Precision Lab</h1>
		<input id="direct-file" type="file" />
		<div id="direct-out">none</div>
		<button id="open-chooser" type="button">Pick File</button>
		<input id="chooser-file" type="file" style="display:none" />
		<div id="chooser-out">none</div>
		<div id="closed-host"></div>
		<div id="closed-status">idle</div>
		<script>
			document.getElementById('direct-file').addEventListener('change', async (e) => {
				const f = e.target.files[0];
				document.getElementById('direct-out').textContent = f ? (f.name + ':' + (await f.text())) : 'empty';
			});
			document.getElementById('open-chooser').addEventListener('click', () => {
				document.getElementById('chooser-file').click();
			});
			document.getElementById('chooser-file').addEventListener('change', async (e) => {
				const f = e.target.files[0];
				document.getElementById('chooser-out').textContent = f ? (f.name + ':' + (await f.text())) : 'empty';
			});
			const host = document.getElementById('closed-host');
			const closed = host.attachShadow({ mode: 'closed' });
			closed.innerHTML = '<button id="closed-btn" type="button">Closed Shadow Action</button><input id="closed-input" type="text" aria-label="Closed Secret Input" value="old" />';
			closed.getElementById('closed-btn').addEventListener('click', () => {
				document.getElementById('closed-status').textContent = 'clicked:' + closed.getElementById('closed-input').value;
			});
		</script>
	</body></html>`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(pageHTML))
	}))
	defer srv.Close()

	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "sample.txt"), []byte("hoxi-upload-ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("API_KEY=secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := New()
	defer s.Close()
	s.SetAgentToken("secret")

	act := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		return request(t, s, ws, "wave2_ax_upload", "action", body, true)
	}
	type actionResp struct {
		State
		Snapshot *struct {
			Text     string `json:"text"`
			Controls []struct {
				Ref    string `json:"ref"`
				Role   string `json:"role"`
				Text   string `json:"text"`
				Source string `json:"source"`
			} `json:"controls"`
		} `json:"snapshot,omitempty"`
		Result   any      `json:"result,omitempty"`
		Uploaded []string `json:"uploaded,omitempty"`
	}
	mustOK := func(body string) actionResp {
		t.Helper()
		w := act(body)
		if w.Code != http.StatusOK {
			t.Fatalf("action %s failed (%d): %s", body, w.Code, w.Body.String())
		}
		var st actionResp
		if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}

	mustOK(fmt.Sprintf(`{"action":"navigate","url":%q}`, srv.URL))

	// 1. Upload via direct selector.
	mustOK(`{"action":"upload","selector":"#direct-file","files":["sample.txt"]}`)
	mustOK(`{"action":"wait","text":"sample.txt:hoxi-upload-ok","timeoutMs":5000}`)

	// 2. Upload via active file chooser dialog (click button -> chooser opens -> upload without selector).
	mustOK(`{"action":"click","selector":"#open-chooser"}`)
	time.Sleep(150 * time.Millisecond)
	mustOK(`{"action":"upload","files":["sample.txt"]}`)
	st := mustOK(`{"action":"snapshot"}`)
	if st.Snapshot == nil || !strings.Contains(st.Snapshot.Text, "sample.txt:hoxi-upload-ok") {
		t.Fatalf("expected file chooser upload output in page text, got %+v", st.Snapshot)
	}

	// 3. Blocked secret/traversal upload returns 409/400.
	for _, bad := range []string{
		`{"action":"upload","selector":"#direct-file","files":[".env"]}`,
		`{"action":"upload","selector":"#direct-file","files":["../outside.txt"]}`,
	} {
		if w := act(bad); w.Code != http.StatusConflict && w.Code != http.StatusBadRequest {
			t.Fatalf("expected 409/400 for %s, got %d: %s", bad, w.Code, w.Body.String())
		}
	}

	// 4. Closed Shadow DOM controls discovered via CDP AXTree and operated by @eN ref!
	var btnRef, inputRef string
	for _, ctrl := range st.Snapshot.Controls {
		if ctrl.Source == "ax" && strings.Contains(ctrl.Text, "Closed Shadow Action") {
			btnRef = ctrl.Ref
		}
		if ctrl.Source == "ax" && strings.Contains(ctrl.Text, "Closed Secret Input") {
			inputRef = ctrl.Ref
		}
	}
	if btnRef == "" || inputRef == "" {
		t.Fatalf("expected closed Shadow DOM controls from AXTree (btn=%q, input=%q), got controls: %+v", btnRef, inputRef, st.Snapshot.Controls)
	}
	mustOK(fmt.Sprintf(`{"action":"type","selector":%q,"text":"ax-updated","clear":true}`, inputRef))
	mustOK(fmt.Sprintf(`{"action":"click","selector":%q}`, btnRef))
	mustOK(`{"action":"wait","text":"clicked:ax-updated","timeoutMs":5000}`)
}

func TestWave2ProjectSharedBackgroundProfile(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") == "" {
		t.Skip("set HOXI_BROWSER_TEST=1 to run real Chrome integration tests")
	}
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_BROWSER_HEADLESS", "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><body><div id="state">ok</div></body></html>`))
	}))
	defer srv.Close()

	dirA := t.TempDir()
	dirB := t.TempDir()

	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	s.SetProfileRoot(filepath.Join(t.TempDir(), "browser-profile"))
	s.SetDefaultMode(DefaultModeBackground)
	s.SetBackgroundProfileScope(BackgroundScopeProject)

	type evalResp struct {
		State
		Result any `json:"result,omitempty"`
	}
	mustAct := func(dir, ses, body string) evalResp {
		t.Helper()
		w := request(t, s, dir, ses, "action", body, true)
		if w.Code != http.StatusOK {
			t.Fatalf("dir=%s ses=%s action=%s => %d: %s", dir, ses, body, w.Code, w.Body.String())
		}
		var st evalResp
		if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}

	// Session 1 in dirA writes localStorage + persistent cookie, then closes.
	st1 := mustAct(dirA, "ses_proj_1", fmt.Sprintf(`{"action":"navigate","url":%q}`, srv.URL))
	if st1.Mode != "background" {
		t.Fatalf("expected background mode, got %q", st1.Mode)
	}
	mustAct(dirA, "ses_proj_1", `{"action":"evaluate","text":"localStorage.setItem('projKey','shared-42'); document.cookie='projCookie=shared-42; max-age=3600; path=/'; 'saved'"}`)
	mustAct(dirA, "ses_proj_1", `{"action":"close"}`)

	// Session 2 in same dirA inherits the project-shared background profile.
	mustAct(dirA, "ses_proj_2", fmt.Sprintf(`{"action":"navigate","url":%q}`, srv.URL))
	st2 := mustAct(dirA, "ses_proj_2", `{"action":"evaluate","text":"localStorage.getItem('projKey') + '|' + document.cookie"}`)
	if !strings.Contains(fmt.Sprint(st2.Result), "shared-42") {
		t.Fatalf("expected session 2 in same project to inherit background profile, got %v", st2.Result)
	}
	mustAct(dirA, "ses_proj_2", `{"action":"close"}`)

	// Forgetting session 1 must NOT wipe the shared project profile.
	s.ForgetSession("ses_proj_1")
	mustAct(dirA, "ses_proj_3", fmt.Sprintf(`{"action":"navigate","url":%q}`, srv.URL))
	st3 := mustAct(dirA, "ses_proj_3", `{"action":"evaluate","text":"localStorage.getItem('projKey')"}`)
	if !strings.Contains(fmt.Sprint(st3.Result), "shared-42") {
		t.Fatalf("expected ForgetSession on one conversation to keep shared project profile, got %v", st3.Result)
	}
	mustAct(dirA, "ses_proj_3", `{"action":"close"}`)

	// Different project dirB must NOT see dirA's shared login.
	mustAct(dirB, "ses_other_proj", fmt.Sprintf(`{"action":"navigate","url":%q}`, srv.URL))
	stOther := mustAct(dirB, "ses_other_proj", `{"action":"evaluate","text":"String(localStorage.getItem('projKey'))"}`)
	if strings.Contains(fmt.Sprint(stOther.Result), "shared-42") {
		t.Fatalf("expected different project directory to be isolated, got %v", stOther.Result)
	}
}

func TestWave2HeadlessPoolMultiScopeIsolation(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") == "" {
		t.Skip("set HOXI_BROWSER_TEST=1 to run real Chrome integration tests")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "1")
	t.Setenv("HOXI_HOME", t.TempDir())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>PoolTest</title></head><body><h1>Pool</h1></body></html>`))
	}))
	defer srv.Close()

	ws := t.TempDir()
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")

	type poolResp struct {
		State
		Result any `json:"result,omitempty"`
	}
	mustAct := func(ses, body string) poolResp {
		t.Helper()
		w := request(t, s, ws, ses, "action", body, true)
		if w.Code != http.StatusOK {
			t.Fatalf("ses=%s action=%s => %d: %s", ses, body, w.Code, w.Body.String())
		}
		var st poolResp
		if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}

	mustAct("pool_1", fmt.Sprintf(`{"action":"navigate","url":%q}`, srv.URL))
	mustAct("pool_2", fmt.Sprintf(`{"action":"navigate","url":%q}`, srv.URL))

	// Confirm both scopes share one pooled Chrome process while owning distinct BrowserContexts.
	s.mu.Lock()
	sc1 := s.scopes[scopeKey{directory: canonicalDir(ws), session: "pool_1"}]
	sc2 := s.scopes[scopeKey{directory: canonicalDir(ws), session: "pool_2"}]
	s.mu.Unlock()
	if sc1 == nil || sc2 == nil {
		t.Fatalf("missing scopes: sc1=%v sc2=%v", sc1, sc2)
	}
	sc1.gate <- struct{}{}
	pid1, ctxID1, pooled1 := chromedp.FromContext(sc1.browser).Browser.Process().Pid, sc1.browserContextID, sc1.pooled
	<-sc1.gate
	sc2.gate <- struct{}{}
	pid2, ctxID2, pooled2 := chromedp.FromContext(sc2.browser).Browser.Process().Pid, sc2.browserContextID, sc2.pooled
	<-sc2.gate

	if !pooled1 || !pooled2 {
		t.Fatalf("expected both temporary scopes to use headlessPool: pooled1=%v pooled2=%v", pooled1, pooled2)
	}
	if pid1 <= 0 || pid1 != pid2 {
		t.Fatalf("expected pooled scopes to share one Chrome PID, got pid1=%d pid2=%d", pid1, pid2)
	}
	if ctxID1 == "" || ctxID2 == "" || ctxID1 == ctxID2 {
		t.Fatalf("expected distinct BrowserContextIDs, got ctxID1=%q ctxID2=%q", ctxID1, ctxID2)
	}

	// Verify cookies, localStorage, and tabs are completely isolated across pooled BrowserContexts.
	mustAct("pool_1", `{"action":"evaluate","text":"localStorage.setItem('iso','only-1'); document.cookie='c=1; path=/'; 'set'"}`)
	mustAct("pool_1", fmt.Sprintf(`{"action":"tab_new","url":%q}`, srv.URL))

	st1 := mustAct("pool_1", `{"action":"snapshot"}`)
	st2 := mustAct("pool_2", `{"action":"evaluate","text":"String(localStorage.getItem('iso')) + '|' + document.cookie"}`)
	if len(st1.Tabs) != 2 {
		t.Fatalf("expected pool_1 to have 2 tabs, got %d", len(st1.Tabs))
	}
	if len(st2.Tabs) != 1 {
		t.Fatalf("expected pool_2 to see only its own 1 tab, got %d", len(st2.Tabs))
	}
	if strings.Contains(fmt.Sprint(st2.Result), "only-1") || strings.Contains(fmt.Sprint(st2.Result), "c=1") {
		t.Fatalf("storage leaked across pooled BrowserContexts: %v", st2.Result)
	}

	// Closing pool_1 must leave pool_2 alive; closing pool_2 shuts down the host and cleans profile.
	mustAct("pool_1", `{"action":"close"}`)
	st2After := mustAct("pool_2", `{"action":"evaluate","text":"document.title"}`)
	if !strings.Contains(fmt.Sprint(st2After.Result), "PoolTest") {
		t.Fatalf("pool_2 broke after closing pool_1: %+v", st2After)
	}

	hostProfile := ""
	s.headlessPool.mu.Lock()
	hostProfile = s.headlessPool.profile
	s.headlessPool.mu.Unlock()

	mustAct("pool_2", `{"action":"close"}`)
	if hostProfile != "" {
		if _, err := os.Stat(hostProfile); !os.IsNotExist(err) {
			t.Fatalf("expected pooled host temp profile %q to be deleted after last scope closed, stat err=%v", hostProfile, err)
		}
	}
}

func canonicalDir(dir string) string {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	return filepath.Clean(dir)
}

var _ = context.Background
