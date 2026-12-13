package runner

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/attachment"
	"github.com/hoxiai/hoxi/internal/llm"
)

type videoReadStream struct {
	stubProtocolStreamClient
	base string
}

func (v *videoReadStream) ResolveStreamTarget(pid, mid string) llm.StreamTarget {
	return llm.StreamTarget{HasEndpoint: true, Protocol: llm.ProtocolOpenAIResponses, BaseURL: v.base, ProviderID: pid, ModelID: mid}
}

func TestClientVideoSnapshotsAreScopedAndNeverReplayedInline(t *testing.T) {
	const mid = "gpt-6.3-astra"
	work := t.TempDir()
	stream := &videoReadStream{base: "https://api.openai.com/v1"}
	s := &Service{streamClient: stream, attachments: attachment.NewStore(t.TempDir())}
	rec := SessionRecord{ID: "ses_clip", Runtime: "native", WorktreePath: work, ProviderID: "openai", ModelID: mid}
	if !s.clientVideoTarget(rec, "openai", mid) {
		t.Fatal("the linked hoxi-agent must support client video reads")
	}
	data := []byte("local-only-mp4")
	if err := os.Mkdir(filepath.Join(work, "inputs"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "inputs", "private.mp4"), data, 0600); err != nil {
		t.Fatal(err)
	}
	staged := MessagePart{Type: "file", Filename: "private.mp4", Mime: "video/mp4", URL: "/api/hoxi/file/content?path=inputs%2Fprivate.mp4&directory=" + url.QueryEscape(work) + "&raw=1"}
	prepare := func(p MessagePart) ([]MessagePart, []NativeContentBlock) {
		stored, delivery, prompt := s.prepareTurnAttachmentsForModel(rec, rec.ProviderID, mid, false, 20, 1, "msg_clip", "analyze", []MessagePart{p})
		if strings.Contains(prompt, work) || strings.Contains(prompt, "private.mp4") {
			t.Fatal("local path escaped")
		}
		return stored, buildNativeUserBlocks(prompt, delivery)
	}
	stored, live := prepare(staged)
	if len(stored) != 2 || len(live) != 2 || live[1].Type != "client_video" || live[1].Data != base64.StdEncoding.EncodeToString(data) || attachment.ResolveRefID(stored[1].URL) == "" {
		t.Fatalf("missing client snapshot: %v %v", stored, live)
	}
	for _, target := range [][2]string{{"openai", mid}, {"google", "gemini-3-pro"}} {
		history := s.projectCanonicalNativeHistory(work, []MessageTurn{{Info: MessageInfo{ID: "msg_clip", Role: "user"}, Parts: stored}}, target[0], target[1])
		for _, msg := range history {
			for _, b := range msg.Content {
				if b.Data != "" || strings.Contains(b.Text, work) {
					t.Fatal("video leaked to a later turn")
				}
			}
		}
	}
	_, live = prepare(stored[1])
	if len(live) != 2 || live[1].Type != "client_video" {
		t.Fatal("immutable attachment not accepted")
	}
	rec.ID = "ses_other"
	_, live = prepare(stored[1])
	if len(live) != 1 || !strings.Contains(live[0].Text, "outside this session") {
		t.Fatal("cross-session read")
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "private.mp4"), data, 0600); err != nil {
		t.Fatal(err)
	}
	staged.URL = "/api/hoxi/file/content?path=private.mp4&directory=" + url.QueryEscape(outside)
	_, live = prepare(staged)
	if len(live) != 1 || !strings.Contains(live[0].Text, "unavailable") {
		t.Fatal("read outside worktree")
	}
	if err := os.Symlink("private.mp4", filepath.Join(work, "inputs", "link.mp4")); err == nil {
		if data := readStagedClientVideo(work, filepath.Join(work, "inputs", "link.mp4"), 1024); data != nil {
			t.Fatal("a symlink should never be read as a staged video")
		}
	}
	if data := readStagedClientVideo(work, filepath.Join(work, "inputs", "private.mp4"), 1); data != nil {
		t.Fatal("accepted staged clip beyond the remaining budget")
	}
	for _, base := range []string{"https://chatgpt.com/backend-api/codex", "https://proxy.example.com/v1"} {
		stream.base = base
		if s.clientVideoTarget(rec, "openai", mid) {
			t.Fatal("unsupported endpoint: " + base)
		}
	}
	stream.base = "https://api.openai.com/v1"
	rec.ID = "ses_clip"
	// Oversized raw data:video/ URLs must never persist raw base64 blobs into stored history.
	oversized := MessagePart{
		Type: "file", Filename: "huge.mp4", Mime: "video/mp4",
		URL: "data:video/mp4;base64," + base64.StdEncoding.EncodeToString(make([]byte, maxStagedNativeInlineBytes+1)),
	}
	storedOversized, liveOversized := prepare(oversized)
	for _, p := range storedOversized {
		if strings.HasPrefix(p.URL, "data:") {
			t.Fatal("oversized raw data:video/ blob persisted in stored history")
		}
	}
	if len(liveOversized) != 1 || !strings.Contains(liveOversized[0].Text, "20 MiB") {
		t.Fatalf("expected 20 MiB limit notice, got %+v", liveOversized)
	}
	// A raw data:video/ clip between 15 MiB and 20 MiB must snapshot into attachments instead of storing inline base64.
	midClip := MessagePart{
		Type: "file", Filename: "medium.mp4", Mime: "video/mp4",
		URL: "data:video/mp4;base64," + base64.StdEncoding.EncodeToString(make([]byte, attachment.MaxAttachmentBytes+1024)),
	}
	storedMid, liveMid := prepare(midClip)
	if len(storedMid) != 2 || attachment.ResolveRefID(storedMid[1].URL) == "" || strings.HasPrefix(storedMid[1].URL, "data:") {
		t.Fatalf("expected 15-20 MiB data:video/ clip to snapshot cleanly, got %+v", storedMid)
	}
	if len(liveMid) != 2 || liveMid[1].Type != "client_video" {
		t.Fatalf("expected client_video block for 15-20 MiB data:video/, got %+v", liveMid)
	}
}

func TestClientVideoApprovalIsOneShot(t *testing.T) {
	ws := t.TempDir()
	s := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(s.CloseAll)
	setTestApprovalPolicy(t, s, ApprovalPolicy{Mode: ApprovalModeTrusted})
	s.gate.waitLimit = 2 * time.Second
	rec := SessionRecord{ID: "ses_video_read", Runtime: "native", WorktreePath: ws}
	if err := s.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	events, unsub := s.Subscribe(rec.ID)
	defer unsub()
	hook := s.nativePermissionHook(rec, "msg_video_read")
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	req := NativePermissionRequest{SessionID: rec.ID, ToolName: "video_read", IsRead: true, ForceAsk: true,
		Input: json.RawMessage(`{"videoID":"clip_test","action":"video_read_call","destination":"https://api.openai.com/v1/responses"}`)}
	for _, reply := range []string{"once", "reject"} {
		req.CallID = "call_" + reply
		result := make(chan error, 1)
		go func() { result <- hook(context.Background(), req) }()
		asked := waitForEvent(t, events, "permission.asked").Properties
		if len(stringList(asked["always"])) != 0 || asked["metadata"].(map[string]any)["desktopOnly"] != true {
			t.Fatal("video approval must be desktop-only and non-reusable")
		}
		for _, bad := range [][2]string{{"tunnel", `{"reply":"once"}`}, {"desktop", `{"reply":"always"}`}, {"desktop", `{"reply":"once","grantClass":true}`}} {
			r := httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/permission/"+firstString(asked["id"])+"/reply", strings.NewReader(bad[1]))
			r.Header.Set(ApprovalSourceHeader, bad[0])
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden {
				t.Fatalf("%v not refused: %d", bad, w.Code)
			}
		}
		replyTestPermission(t, s, firstString(asked["id"]), reply, "")
		if err := <-result; (err == nil) != (reply == "once") {
			t.Fatalf("reply %s: %v", reply, err)
		}
	}
	// Even if a caller omits ForceAsk, video_read must still require desktop one-shot confirmation.
	noForceReq := req
	noForceReq.ForceAsk = false
	noForceReq.CallID = "call_no_force"
	noForceReq.Input = json.RawMessage(`{"videoID":"clip_no_force","action":"video_read_call","destination":"https://api.openai.com/v1/responses"}`)
	noForceResult := make(chan error, 1)
	go func() { noForceResult <- hook(context.Background(), noForceReq) }()
	askedNoForce := waitForEvent(t, events, "permission.asked").Properties
	if askedNoForce["permission"] != "video_read" || askedNoForce["metadata"].(map[string]any)["desktopOnly"] != true {
		t.Fatalf("video_read without ForceAsk bypassed desktop one-shot gate: %+v", askedNoForce)
	}
	replyTestPermission(t, s, firstString(askedNoForce["id"]), "reject", "")
	if err := <-noForceResult; err == nil {
		t.Fatal("rejected video_read without ForceAsk unexpectedly succeeded")
	}

	setTestApprovalPolicy(t, s, ApprovalPolicy{Mode: ApprovalModeUnattended})
	if err := hook(t.Context(), req); err == nil {
		t.Fatal("unattended video read must fail closed")
	}
	if err := hook(t.Context(), noForceReq); err == nil {
		t.Fatal("unattended video read without ForceAsk must fail closed")
	}
}
