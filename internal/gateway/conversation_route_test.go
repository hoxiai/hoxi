package gateway

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/skills"
)

type upstreamCall struct {
	method, path, query, body string
}

func newConversationGateway(t *testing.T) (*Gateway, func() []upstreamCall) {
	t.Helper()
	var mu sync.Mutex
	var calls []upstreamCall
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, upstreamCall{r.Method, r.URL.Path, r.URL.RawQuery, string(body)})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/session":
			_, _ = io.WriteString(w, `[{"id":"ses_oc","time":{"updated":5}},{"id":"ses_engine","time":{"updated":9}},{"id":"ses_tagged","time":{"updated":7},"metadata":{"hoxiConversation":"ses_cld_owned"}}]`)
		case r.URL.Path == "/session/status":
			_, _ = io.WriteString(w, `{"ses_oc":{"type":"retry","attempt":2},"ses_engine":{"type":"busy"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/session":
			_, _ = io.WriteString(w, `{"id":"ses_new","title":"created"}`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	}))
	t.Cleanup(upstream.Close)

	root := t.TempDir()
	t.Setenv("HOXI_SESSION_STORE_DIR", t.TempDir())
	gw := New(upstream.Listener.Addr().(*net.TCPAddr).Port, "pass", root, nil, nil)
	t.Cleanup(gw.CloseBrowser)
	rec := runner.SessionRecord{ID: "ses_cld_owned", Runtime: "claude-code", ProjectDir: root, WorktreePath: root,
		SandboxMode: "local", Title: "owned", UpdatedAt: 10, OpenCodeIDs: []string{"ses_engine"},
		Turns: []runner.MessageTurn{{
			Info:  runner.MessageInfo{ID: "msg", SessionID: "ses_cld_owned", Role: "user"},
			Parts: []runner.MessagePart{{ID: "prt", SessionID: "ses_cld_owned", MessageID: "msg", Type: "text", Text: "hi"}},
		}}}
	if err := gw.runner.Store().Put(rec); err != nil {
		t.Fatal(err)
	}
	// Re-read the store so the engine handle is registered as managed.
	gw.runner.ConfigureOpenCode(upstream.URL, "pass")
	return gw, func() []upstreamCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]upstreamCall(nil), calls...)
	}
}

func serve(gw *Gateway, method, target, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	gw.ServeHTTP(rec, localRequest(method, target, reader))
	return rec
}

func TestConversationListMergesOwnersAndHidesEngineHandles(t *testing.T) {
	gw, _ := newConversationGateway(t)
	res := serve(gw, http.MethodGet, "/api/hoxi/sessions", "")
	var list []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || res.Code != http.StatusOK {
		t.Fatalf("list: %d %s", res.Code, res.Body.String())
	}
	if len(list) != 2 || list[0].ID != "ses_cld_owned" || list[1].ID != "ses_oc" {
		t.Fatalf("list = %+v", list)
	}

	res = serve(gw, http.MethodGet, "/api/hoxi/sessions/status", "")
	var statuses map[string]map[string]interface{}
	if err := json.Unmarshal(res.Body.Bytes(), &statuses); err != nil {
		t.Fatalf("status: %s", res.Body.String())
	}
	if _, leaked := statuses["ses_engine"]; leaked || statuses["ses_oc"]["attempt"] != float64(2) {
		t.Fatalf("statuses = %v", statuses)
	}
}

func TestTunnelConversationListRepairsColdNativeTitles(t *testing.T) {
	root, storeDir := t.TempDir(), t.TempDir()
	t.Setenv("HOXI_SESSION_STORE_DIR", storeDir)
	seed := runner.NewStore(storeDir)
	const placeholder = "Hoxi Native Session"
	legacyTurns := []runner.MessageTurn{
		{Info: runner.MessageInfo{ID: "msg_a", Role: "assistant"}, Parts: []runner.MessagePart{{ID: "prt_a", MessageID: "msg_a", Type: "text", Text: "Not the title"}}},
		{Info: runner.MessageInfo{ID: "msg_u", Role: "user"}, Parts: []runner.MessagePart{{ID: "prt_u", MessageID: "msg_u", Type: "text", Text: "\n  修复会话列表标题\n后续内容"}}},
	}
	for _, rec := range []runner.SessionRecord{
		{ID: "ses_nat_legacy", Runtime: "native", Title: placeholder, UpdatedAt: 10, Turns: legacyTurns},
		{ID: "ses_cld_legacy", Runtime: "claude-code", Title: "Claude Code Session", UpdatedAt: 15, Turns: legacyTurns},
		{ID: "ses_cdx_cn_placeholder", Runtime: "codex", Title: "新会话", UpdatedAt: 12, Turns: legacyTurns},
		{ID: "ses_nat_named", Runtime: "native", Title: "My custom title", UpdatedAt: 20, Turns: legacyTurns},
		{ID: "ses_nat_empty", Runtime: "native", Title: placeholder, UpdatedAt: 5},
	} {
		rec.ProjectDir, rec.WorktreePath, rec.SandboxMode = root, root, "local"
		if err := seed.Put(rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := seed.Put(runner.SessionRecord{
		ID: "ses_cld_direct", Runtime: "claude-code", Title: "新会话", UpdatedAt: 1,
		ProjectDir: root, WorktreePath: root, SandboxMode: "local", Turns: legacyTurns,
	}); err != nil {
		t.Fatal(err)
	}
	gw := New(0, "", root, nil, nil)
	t.Cleanup(gw.CloseBrowser)
	t.Cleanup(gw.runner.CloseAll)

	singleRes := httptest.NewRecorder()
	gw.serveTunnelRequest(singleRes, localRequest(http.MethodGet, "/api/hoxi/sessions/ses_cld_direct?directory="+url.QueryEscape(root), nil))
	var single runner.SessionInfo
	if err := json.Unmarshal(singleRes.Body.Bytes(), &single); err != nil || singleRes.Code != http.StatusOK || single.Title != "修复会话列表标题" {
		t.Fatalf("GET single session did not repair Chinese placeholder title: %d %s (%v)", singleRes.Code, singleRes.Body.String(), err)
	}

	res := httptest.NewRecorder()
	gw.serveTunnelRequest(res, localRequest(http.MethodGet, "/api/hoxi/sessions?directory="+url.QueryEscape(root), nil))
	var list []runner.SessionInfo
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || res.Code != http.StatusOK || len(list) != 6 {
		t.Fatalf("GET sessions: %d %s (%v)", res.Code, res.Body.String(), err)
	}
	byID := map[string]runner.SessionInfo{}
	for _, item := range list {
		byID[item.ID] = item
	}
	if byID["ses_nat_named"].Title != "My custom title" ||
		byID["ses_nat_legacy"].Title != "修复会话列表标题" || byID["ses_nat_legacy"].Time.Updated != 10 ||
		byID["ses_cld_legacy"].Title != "修复会话列表标题" || byID["ses_cld_legacy"].Time.Updated != 15 ||
		byID["ses_cdx_cn_placeholder"].Title != "修复会话列表标题" || byID["ses_cdx_cn_placeholder"].Time.Updated != 12 ||
		byID["ses_nat_empty"].Title != placeholder {
		t.Fatalf("unexpected session summaries: %+v", list)
	}
	for _, id := range []string{"ses_nat_legacy", "ses_cld_legacy", "ses_cdx_cn_placeholder", "ses_cld_direct"} {
		if gw.runner.Store().IsTurnsLoaded(id) {
			t.Fatalf("listing hydrated legacy chat history for %s", id)
		}
		if rec, ok := runner.NewStore(storeDir).Meta(id); !ok || rec.Title != "修复会话列表标题" {
			t.Fatalf("reopening store lost title for %s: %+v", id, rec)
		}
	}
}

func TestConversationRoutesToOwningBackend(t *testing.T) {
	gw, calls := newConversationGateway(t)

	res := serve(gw, http.MethodGet, "/api/hoxi/sessions/ses_cld_owned", "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"id":"ses_cld_owned"`) {
		t.Fatalf("owned get: %d %s", res.Code, res.Body.String())
	}
	before := len(calls())

	res = serve(gw, http.MethodGet, "/api/hoxi/sessions/ses_oc/message?limit=100", "")
	got := calls()
	if res.Code != http.StatusOK || len(got) != before+1 || got[before].path != "/session/ses_oc/message" || got[before].query != "limit=100" {
		t.Fatalf("unadopted message route: %d %+v", res.Code, got)
	}

	res = serve(gw, http.MethodPost, "/api/hoxi/sessions/ses_cld_owned/summarize", "{}")
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != "false" {
		t.Fatalf("owned summarize: %d %s", res.Code, res.Body.String())
	}
	res = serve(gw, http.MethodPost, "/api/hoxi/sessions/ses_cld_owned/revert", `{"messageID":"msg"}`)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"revert":{"messageID":"msg","codeChanged":false}`) {
		t.Fatalf("owned revert: %d %s", res.Code, res.Body.String())
	}
	res = serve(gw, http.MethodGet, "/api/hoxi/sessions/ses_cld_owned/diff", "")
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != "[]" {
		t.Fatalf("owned local session with no edits must return empty diff: %d %s", res.Code, res.Body.String())
	}
	if len(calls()) != before+1 {
		t.Fatalf("owned routes reached OpenCode: %+v", calls())
	}

	res = serve(gw, http.MethodPost, "/api/hoxi/sessions", `{"title":"created"}`)
	got = calls()
	last := got[len(got)-1]
	var created runner.SessionInfo
	if err := json.Unmarshal(res.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v (%s)", err, res.Body.String())
	}
	if res.Code != http.StatusOK || last.method != http.MethodPost || last.path != "/session" || !strings.Contains(last.body, `"title":"created"`) || !strings.Contains(last.body, `"hoxiConversation":"`+created.ID+`"`) {
		t.Fatalf("create: %d %+v", res.Code, last)
	}
	if !strings.HasPrefix(created.ID, "ses_hoxi_") || !created.Managed || created.Runtime != "opencode" || !gw.runner.OwnsSession(created.ID) || !gw.runner.IsManagedOpenCodeSession("ses_new") {
		t.Fatalf("created session not owned by Hoxi: %+v", created)
	}
	rec, ok := gw.runner.Store().Get(created.ID)
	if !ok || rec.ExternalID != "ses_new" || len(rec.OpenCodeIDs) != 1 || rec.OpenCodeIDs[0] != "ses_new" {
		t.Fatalf("expected backing OpenCode handle ses_new in OpenCodeIDs: %+v", rec)
	}
	beforeOwnedGet := len(calls())
	if getRes := serve(gw, http.MethodGet, "/api/hoxi/sessions/"+created.ID, ""); getRes.Code != http.StatusOK || len(calls()) != beforeOwnedGet {
		t.Fatalf("newly created OpenCode session did not route to Hoxi store: %d", getRes.Code)
	}

	if res := serve(gw, http.MethodGet, "/api/hoxi/sessions/", ""); res.Code != http.StatusNotFound {
		t.Fatalf("empty id: %d", res.Code)
	}
}

func TestSkillSelectionAdoptsOldSessionAndStripsUpstreamField(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOXI_SESSION_STORE_DIR", t.TempDir())

	var mu sync.Mutex
	var postedBodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/skill":
			_, _ = io.WriteString(w, `[{"name":"review-changes","description":"Review diff","location":"<built-in>","content":"# Review steps"}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/session/ses_legacy":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"id":        "ses_legacy",
				"directory": root,
				"title":     "Legacy Chat",
				"time":      map[string]int64{"created": 1, "updated": 2},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/session/status":
			_, _ = io.WriteString(w, `{}`)
		case r.Method == http.MethodGet && r.URL.Path == "/session/ses_legacy/message":
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && r.URL.Path == "/event":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case r.Method == http.MethodPost && r.URL.Path == "/session/ses_legacy/message":
			mu.Lock()
			postedBodies = append(postedBodies, string(body))
			mu.Unlock()
			_, _ = io.WriteString(w, `{}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(upstream.Close)

	gw := New(upstream.Listener.Addr().(*net.TCPAddr).Port, "pass", root, nil, nil)
	t.Cleanup(gw.CloseBrowser)

	// 1. Fetch skill list via gateway
	listRes := serve(gw, http.MethodGet, "/api/hoxi/skills/list?directory="+url.QueryEscape(root), "")
	if listRes.Code != http.StatusOK {
		t.Fatalf("skills list: %d %s", listRes.Code, listRes.Body.String())
	}
	var skillList skills.ListResponse
	if err := json.Unmarshal(listRes.Body.Bytes(), &skillList); err != nil || len(skillList.Skills) != 1 {
		t.Fatalf("unexpected skill list: %+v (%v)", skillList, err)
	}
	skillKey := skillList.Skills[0].Key

	// 2. Reject invalid skill key before dispatching
	badPrompt := `{"agent":"build","parts":[{"type":"text","text":"check diff"}],"skillSelection":{"key":"skl_wrong","name":"review-changes"}}`
	badRes := serve(gw, http.MethodPost, "/api/hoxi/sessions/ses_legacy/prompt_async?directory="+url.QueryEscape(root), badPrompt)
	if badRes.Code != http.StatusConflict {
		t.Fatalf("expected 409 for mismatched skill key, got %d: %s", badRes.Code, badRes.Body.String())
	}

	// 3. Valid skillSelection adopts legacy OpenCode session and strips skillSelection from upstream payload
	goodPrompt := `{"agent":"build","parts":[{"type":"text","text":"请审查这次改动"}],"skillSelection":{"key":"` + skillKey + `","name":"review-changes"}}`
	goodRes := serve(gw, http.MethodPost, "/api/hoxi/sessions/ses_legacy/prompt_async?directory="+url.QueryEscape(root), goodPrompt)
	if goodRes.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid skillSelection prompt, got %d: %s", goodRes.Code, goodRes.Body.String())
	}
	if !gw.runner.OwnsSession("ses_legacy") {
		t.Fatalf("expected ses_legacy to be adopted into runner store")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(postedBodies)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	if len(postedBodies) != 1 {
		mu.Unlock()
		t.Fatalf("expected 1 upstream message post, got %d", len(postedBodies))
	}
	sentBody := postedBodies[0]
	mu.Unlock()

	if strings.Contains(sentBody, "skillSelection") || strings.Contains(sentBody, "hoxiSkill") {
		t.Fatalf("upstream payload must not contain skillSelection or hoxiSkill metadata: %s", sentBody)
	}
	if !strings.Contains(sentBody, "review-changes") || !strings.Contains(sentBody, "请审查这次改动") {
		t.Fatalf("upstream payload missing skill instruction or user text: %s", sentBody)
	}
}

func TestSkillSelectionProbeKeepsLargeBodies(t *testing.T) {
	big := `"parts":[{"type":"file","url":"data:image/png;base64,` + strings.Repeat("A", 3<<20) + `"}]`
	for _, tc := range []struct {
		payload string
		want    bool
	}{
		{`{"skillSelection":{"name":"x"},` + big + `}`, true},
		{`{` + big + `,"skillSelection":{"name":"x"}}`, true},
		{`{` + big + `,"skillSelection":null}`, false},
		{`{` + big + `}`, false},
		{`not json`, false},
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/hoxi/sessions/ses_1/prompt_async", strings.NewReader(tc.payload))
		if got := requestNeedsRunner(r, nil); got != tc.want {
			t.Fatalf("requestNeedsRunner = %v, want %v", got, tc.want)
		}
		got, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.payload {
			t.Fatalf("body changed: got %d bytes, want %d", len(got), len(tc.payload))
		}
	}
}

func TestConversationListFiltersByProjectID(t *testing.T) {
	gw, _ := newConversationGateway(t)
	rootProject, err := gw.workspaces.EnsureProjectForDirectory(gw.rootDir)
	if err != nil {
		t.Fatal(err)
	}
	otherRoot := t.TempDir()
	otherProject, err := gw.workspaces.EnsureProjectForDirectory(otherRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range []runner.SessionRecord{
		{ID: "ses_in_root", ProjectID: rootProject, Runtime: "claude-code", ProjectDir: gw.rootDir, WorktreePath: gw.rootDir, SandboxMode: "local", UpdatedAt: 11},
		{ID: "ses_in_other", ProjectID: otherProject, Runtime: "claude-code", ProjectDir: otherRoot, WorktreePath: otherRoot, SandboxMode: "local", UpdatedAt: 12},
	} {
		if err := gw.runner.Store().Put(rec); err != nil {
			t.Fatal(err)
		}
	}

	res := serve(gw, http.MethodGet, "/api/hoxi/sessions?projectID="+url.QueryEscape(rootProject), "")
	if res.Code != http.StatusOK {
		t.Fatalf("list: %d %s", res.Code, res.Body.String())
	}
	var list []struct {
		ID        string `json:"id"`
		ProjectID string `json:"projectID"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, item := range list {
		seen[item.ID] = true
		if item.ID == "ses_oc" && item.ProjectID != rootProject {
			t.Fatalf("unadopted OpenCode session project = %q, want %q", item.ProjectID, rootProject)
		}
	}
	if !seen["ses_in_root"] || seen["ses_in_other"] {
		t.Fatalf("project-filtered list = %+v", list)
	}

	res = serve(gw, http.MethodGet, "/api/hoxi/projects/resolve?directory="+url.QueryEscape(gw.rootDir), "")
	var resolved struct {
		ProjectID string `json:"projectID"`
	}
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &resolved) != nil {
		t.Fatalf("resolve: %d %s", res.Code, res.Body.String())
	}
	if resolved.ProjectID != rootProject {
		t.Fatalf("resolved project = %q, want %q", resolved.ProjectID, rootProject)
	}
}

func TestConversationListDoesNotLeakNestedOpenCodeSessions(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "child")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/session":
			_ = json.NewEncoder(w).Encode([]map[string]interface{}{
				{"id": "ses_parent_engine", "directory": root, "time": map[string]int64{"updated": 1}},
				{"id": "ses_child_engine", "directory": child, "time": map[string]int64{"updated": 2}},
			})
		case r.URL.Path == "/session/status":
			_, _ = io.WriteString(w, `{}`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	}))
	t.Cleanup(upstream.Close)
	t.Setenv("HOXI_SESSION_STORE_DIR", t.TempDir())
	gw := New(upstream.Listener.Addr().(*net.TCPAddr).Port, "pass", root, nil, nil)
	t.Cleanup(gw.CloseBrowser)
	parentProject, err := gw.workspaces.EnsureProjectForDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	childProject, err := gw.workspaces.EnsureProjectForDirectory(child)
	if err != nil {
		t.Fatal(err)
	}
	ids := func(projectID, directory string) []string {
		t.Helper()
		res := serve(gw, http.MethodGet, "/api/hoxi/sessions?projectID="+url.QueryEscape(projectID)+
			"&directory="+url.QueryEscape(directory), "")
		if res.Code != http.StatusOK {
			t.Fatalf("list: %d %s", res.Code, res.Body.String())
		}
		var list []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(list))
		for _, item := range list {
			out = append(out, item.ID)
		}
		return out
	}
	if got := ids(parentProject, root); len(got) != 1 || got[0] != "ses_parent_engine" {
		t.Fatalf("parent list = %v", got)
	}
	if got := ids(childProject, child); len(got) != 1 || got[0] != "ses_child_engine" {
		t.Fatalf("child list = %v", got)
	}
}
