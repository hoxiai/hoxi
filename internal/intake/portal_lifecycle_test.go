package intake

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func createPortalLink(t *testing.T, svc *Service) Link {
	t.Helper()
	pub, err := svc.CreateLink(CreateLinkInput{Directory: t.TempDir(), Label: "QA"})
	if err != nil {
		t.Fatal(err)
	}
	link, err := svc.AuthorizePortalToken(strings.TrimPrefix(pub.PortalPath, "/qa/"))
	if err != nil {
		t.Fatal(err)
	}
	return link
}

func TestIntakePortalRevocation(t *testing.T) {
	for _, reason := range []string{"delete", "close", "expire"} {
		t.Run(reason, func(t *testing.T) {
			svc := NewService("", newFakeAttachments(), nil, nil)
			t.Cleanup(svc.Close)
			link := createPortalLink(t, svc)
			other := createPortalLink(t, svc)
			att, err := svc.SavePortalAttachment(link, "file.png", "image/png", []byte("file"))
			if err != nil {
				t.Fatal(err)
			}
			input := SubmitTaskInput{Title: "report", Description: "details", AttachmentIDs: []string{att.ID}}
			task, err := svc.SubmitPortalTask(link, input)
			if err != nil {
				t.Fatal(err)
			}
			ch, unsub := svc.SubscribePortal(link.ID)
			defer unsub()
			otherCh, stopOther := svc.SubscribePortal(other.ID)
			defer stopOther()
			svc.broadcastPortal(link.ID, SanitizedStreamEvent{Type: "task.updated", TaskID: task.ID})
			switch reason {
			case "delete":
				if err := svc.DeleteLink(link.ID); err != nil {
					t.Fatal(err)
				}
			case "close":
				svc.Close()
			case "expire":
				expired := link
				expired.ExpiresAt = time.Now().Add(-time.Second).UnixMilli()
				svc.links[link.ID] = expired
			}
			svc.broadcastPortal(link.ID, SanitizedStreamEvent{Type: "timeline.updated", TaskID: task.ID})
			late, stopLate := svc.SubscribePortal(link.ID)
			defer stopLate()
			for _, stream := range []<-chan SanitizedStreamEvent{ch, late} {
				select {
				case _, ok := <-stream:
					if ok {
						t.Fatal("revoked subscriber received a queued event")
					}
				default:
					t.Fatal("revoked subscription still open")
				}
			}
			if _, err := svc.AuthorizePortalToken(link.Token); !errors.Is(err, ErrUnauthorizedToken) {
				t.Fatal("revoked token still accepted")
			}
			if _, err := svc.SubmitPortalTask(link, input); !errors.Is(err, ErrUnauthorizedToken) {
				t.Errorf("stale submit: %v", err)
			}
			if _, err := svc.SubmitPortalFeedback(link, PortalFeedbackInput{TaskID: task.ID, Action: "pass"}); !errors.Is(err, ErrUnauthorizedToken) {
				t.Errorf("stale feedback: %v", err)
			}
			if _, _, err := svc.ReadPortalAttachment(link, att.ID); !errors.Is(err, ErrUnauthorizedToken) {
				t.Errorf("stale attachment: %v", err)
			}
			if _, err := svc.PortalTimeline(link, task.ID); !errors.Is(err, ErrUnauthorizedToken) || len(svc.ListPortalTasks(link)) != 0 {
				t.Fatal("stale link retained task visibility")
			}
			if items := svc.ListDesktopTasks(link.Directory); len(items) != 1 || items[0].Status != StatusStaged {
				t.Fatal("revocation changed the desktop ledger")
			}
			if reason != "close" {
				svc.broadcastPortal(other.ID, SanitizedStreamEvent{Type: "task.updated"})
				select {
				case _, ok := <-otherCh:
					if !ok {
						t.Fatal("unrelated subscriber closed")
					}
				default:
					t.Fatal("other subscriber stopped receiving events")
				}
			}
		})
	}
}

type revokingPortalReader struct {
	*fakeAttachments
	*fakeSessions
	revoke func()
}

func (r revokingPortalReader) ReadBytes(id string) (AttachmentRef, []byte, error) {
	meta, data, err := r.fakeAttachments.ReadBytes(id)
	r.revoke()
	return meta, data, err
}

func (r revokingPortalReader) SanitizedTimeline(string) (SanitizedTimeline, bool) {
	r.revoke()
	return SanitizedTimeline{Busy: true}, true
}

func TestIntakePortalRevokedDuringRead(t *testing.T) {
	for _, resource := range []string{"attachment", "timeline"} {
		t.Run(resource, func(t *testing.T) {
			reader := &revokingPortalReader{fakeAttachments: newFakeAttachments(), fakeSessions: &fakeSessions{}}
			svc := NewService("", reader, reader, nil)
			t.Cleanup(svc.Close)
			link := createPortalLink(t, svc)
			reader.revoke = func() {
				if err := svc.DeleteLink(link.ID); err != nil {
					t.Fatal(err)
				}
			}
			if resource == "attachment" {
				att, err := svc.SavePortalAttachment(link, "image.png", "image/png", []byte("private"))
				if err != nil {
					t.Fatal(err)
				}
				meta, data, err := svc.ReadPortalAttachment(link, att.ID)
				if !errors.Is(err, ErrUnauthorizedToken) || data != nil || meta.ID != "" {
					t.Fatal("attachment read survived revocation")
				}
				return
			}
			svc.tasks["tsk"] = TaskItem{ID: "tsk", LinkID: link.ID, SessionID: "ses"}
			tl, err := svc.PortalTimeline(link, "tsk")
			if !errors.Is(err, ErrUnauthorizedToken) || tl.Busy || tl.TaskID != "" {
				t.Fatal("timeline read survived revocation")
			}
		})
	}
}

func TestIntakePortalDeleteRollbackKeepsSubscription(t *testing.T) {
	svc := NewService("", nil, nil, nil)
	t.Cleanup(svc.Close)
	link := createPortalLink(t, svc)
	ch, stop := svc.SubscribePortal(link.ID)
	defer stop()
	svc.store.writeHook = func() error {
		svc.broadcastPortal(link.ID, SanitizedStreamEvent{Type: "task.updated", TaskID: "pending"})
		return os.ErrPermission
	}
	if !errors.Is(svc.DeleteLink(link.ID), os.ErrPermission) {
		t.Fatal("failed delete must be reported")
	}
	svc.broadcastPortal(link.ID, SanitizedStreamEvent{Type: "task.updated", TaskID: "restored"})
	select {
	case evt, ok := <-ch:
		if !ok || evt.TaskID != "restored" {
			t.Fatal("subscription terminated or received data during a failed delete")
		}
	default:
		t.Fatal("subscription not restored after rollback")
	}
}

func TestIntakePortalDoesNotExposeLedgerErrors(t *testing.T) {
	svc := NewService("", nil, nil, nil)
	t.Cleanup(svc.Close)
	link := createPortalLink(t, svc)
	svc.store.writeHook = func() error {
		return &os.LinkError{Op: "rename", Old: "/local/private-ledger.tmp", New: "/local/private-ledger.json", Err: os.ErrPermission}
	}
	req := httptest.NewRequest("POST", "/api/hoxi/intake/portal/tasks", strings.NewReader(`{"title":"test","description":"details"}`))
	req.Header.Set("X-Hoxi-Intake-Token", link.Token)
	w := httptest.NewRecorder()
	svc.ServePortalHTTP(w, req)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "private-ledger") || len(svc.ListDesktopTasks("")) != 0 {
		t.Fatal("portal exposed the ledger error or kept a failed submission")
	}
}

type portalStreamRecorder struct {
	*httptest.ResponseRecorder
	started chan struct{}
	once    sync.Once
}

func (w *portalStreamRecorder) Flush() {
	w.ResponseRecorder.Flush()
	w.once.Do(func() { close(w.started) })
}

func TestIntakePortalStreamStopsOnRevokeOrShutdown(t *testing.T) {
	for _, reason := range []string{"delete", "close", "expire", "cancel"} {
		t.Run(reason, func(t *testing.T) {
			svc := NewService("", nil, nil, nil)
			t.Cleanup(svc.Close)
			link := createPortalLink(t, svc)
			if reason == "expire" {
				link.ExpiresAt = time.Now().Add(500 * time.Millisecond).UnixMilli()
				svc.links[link.ID] = link
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/hoxi/intake/portal/stream", nil)
			req.Header.Set("X-Hoxi-Intake-Token", link.Token)
			w := &portalStreamRecorder{ResponseRecorder: httptest.NewRecorder(), started: make(chan struct{})}
			done := make(chan struct{})
			go func() {
				defer close(done)
				svc.ServePortalHTTP(w, req)
			}()
			select {
			case <-w.started:
			case <-time.After(2 * time.Second):
				t.Fatal("SSE did not start")
			}
			switch reason {
			case "delete":
				if err := svc.DeleteLink(link.ID); err != nil {
					t.Fatal(err)
				}
			case "close":
				svc.Close()
			case "cancel":
				cancel()
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("SSE did not stop")
			}
			if len(svc.portalSubs) != 0 || w.Code != http.StatusOK {
				t.Fatalf("leaked subscriber or unexpected SSE status: %d", w.Code)
			}
			if got := strings.Contains(w.Body.String(), `"type":"revoked"`); got != (reason == "delete" || reason == "expire") {
				t.Fatalf("unexpected terminal notification on %s: %s", reason, w.Body.String())
			}
		})
	}
}
