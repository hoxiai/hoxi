package recall

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"

	"github.com/hoxiai/hoxi/internal/runner/sessionstore"
)

type fakeSource struct {
	sessions []Session
	byDir    map[string][]Session
	calls    int
	err      error
	onRead   func()
}

func (f *fakeSource) Sessions(_ context.Context, directory string) ([]Session, error) {
	f.calls++
	if f.onRead != nil {
		f.onRead()
	}
	if f.byDir != nil {
		return f.byDir[directory], f.err
	}
	return f.sessions, f.err
}

func fixtureSource() *fakeSource {
	return &fakeSource{sessions: []Session{
		{
			ID: "ses_a", Title: "Fix token refresh", UpdatedAt: 20,
			Turns: []Turn{
				{Role: "user", Text: "The token refresh loop is broken", Created: 10},
				{Role: "assistant", Text: "I moved the token refresh into the auth middleware", Created: 11},
			},
		},
		{
			ID: "ses_b", Title: "Unrelated work", UpdatedAt: 10,
			Turns: []Turn{{Role: "assistant", Text: "Refactored the settings panel", Created: 5}},
		},
	}}
}

func TestCanceledSearchStopsBeforeNextWorkspaceAndDiscardsPartialIndex(t *testing.T) {
	source := fixtureSource()
	svc := NewService(source)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	source.onRead = cancel // A disk read may complete just after the palette closes.
	_, err := svc.SearchDirectories(ctx, []string{"/repo-a", "/repo-b"}, "token", 8)
	if !errors.Is(err, context.Canceled) || source.calls != 1 || len(svc.cache) != 0 || len(svc.inflight) != 0 {
		t.Fatalf("canceled search: err=%v reads=%d cache=%d inflight=%d", err, source.calls, len(svc.cache), len(svc.inflight))
	}
	if _, err := svc.Search(ctx, "/repo-a", "token", 8); !errors.Is(err, context.Canceled) || source.calls != 1 {
		t.Fatalf("already canceled request read history: %v, calls=%d", err, source.calls)
	}
}

func TestLiveSearchTakesOverCanceledIndex(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source := fixtureSource()
		svc := NewService(source)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		source.onRead = func() {
			if source.calls == 1 {
				<-ctx.Done()
			}
		}
		first := make(chan error, 1)
		go func() {
			_, err := svc.Search(ctx, "/repo", "old", 8)
			first <- err
		}()
		synctest.Wait()
		second := make(chan error, 1)
		go func() {
			resp, err := svc.Search(context.Background(), "/repo", "token", 8)
			if err == nil && len(resp.Results) != 1 {
				err = errors.New("live query lost its match")
			}
			second <- err
		}()
		synctest.Wait()
		cancel()
		if a, b := <-first, <-second; !errors.Is(a, context.Canceled) || b != nil || source.calls != 2 {
			t.Fatalf("first=%v second=%v reads=%d", a, b, source.calls)
		}
	})
}

func TestLiveSearchRetriesExpiredOwnerOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source := fixtureSource()
		svc := NewService(source)
		owner := &recallFlight{done: make(chan struct{}), err: context.DeadlineExceeded}
		svc.inflight["dir"] = owner
		result := make(chan error, 1)
		go func() {
			_, err := svc.index(context.Background(), "dir")
			result <- err
		}()
		synctest.Wait()
		delete(svc.inflight, "dir")
		close(owner.done)
		if err := <-result; err != nil || source.calls != 1 {
			t.Fatalf("live query inherited expired owner's failure: %v, calls=%d", err, source.calls)
		}
	})
}

func TestSearchReturnsBestTurnPerSession(t *testing.T) {
	source := fixtureSource()
	svc := NewService(source)
	response, err := svc.Search(context.Background(), "/repo", "token refresh", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Results) != 1 {
		t.Fatalf("expected one matching session, got %#v", response.Results)
	}
	if response.Results[0].SessionID != "ses_a" || response.Results[0].Role != "assistant" {
		t.Fatalf("unexpected result: %#v", response.Results[0])
	}
	if source.calls != 1 {
		t.Fatalf("source should be loaded once, got %d", source.calls)
	}
}

func TestSearchMatchesSessionTitlesWithoutTurns(t *testing.T) {
	source := &fakeSource{sessions: []Session{{ID: "ses_c", Title: "Database migration plan", UpdatedAt: 1}}}
	svc := NewService(source)
	response, err := svc.Search(context.Background(), "/repo", "migration", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Results) != 1 || response.Results[0].SessionID != "ses_c" {
		t.Fatalf("title-only session not found: %#v", response.Results)
	}
	if response.Results[0].Snippet != "Database migration plan" {
		t.Fatalf("expected title snippet, got %q", response.Results[0].Snippet)
	}
}

func TestSearchValidatesInput(t *testing.T) {
	svc := NewService(fixtureSource())
	if _, err := svc.Search(context.Background(), "", "q", 5); err == nil {
		t.Fatal("expected empty directory to fail")
	}
	source := &fakeSource{err: errors.New("upstream unavailable")}
	if _, err := NewService(source).Search(context.Background(), "/repo", "q", 5); err == nil {
		t.Fatal("expected source errors to surface")
	}
	if _, err := NewService(nil).Search(context.Background(), "/repo", "q", 5); err == nil {
		t.Fatal("expected a missing source to fail")
	}
}

func TestEmptyQueryReturnsNoResults(t *testing.T) {
	svc := NewService(fixtureSource())
	response, err := svc.Search(context.Background(), "/repo", "  ", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Results) != 0 {
		t.Fatalf("expected no results, got %#v", response.Results)
	}
}

func TestSearchDirectoriesMergesMultipleWorkspacesOverHTTP(t *testing.T) {
	source := &fakeSource{
		byDir: map[string][]Session{
			"/repo-a": {
				{
					ID: "ses_a1", Title: "Seatbelt port snapshot", Directory: "/repo-a", UpdatedAt: 200,
					Turns: []Turn{{Role: "assistant", Text: "Refreshed loopback port snapshot for Seatbelt partitions", Created: 190}},
				},
			},
			"/repo-b": {
				{
					ID: "ses_b1", Title: "Unrelated UI", Directory: "/repo-b", UpdatedAt: 150,
					Turns: []Turn{{Role: "user", Text: "Why did Seatbelt block the port snapshot?", Created: 140}},
				},
			},
		},
	}
	svc := NewService(source)
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/hoxi/recall/search?directory=/repo-a&directory=/repo-b&q=Seatbelt+snapshot&limit=10", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp Response
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode recall response: %v", err)
	}
	if len(resp.Results) != 2 {
		t.Fatalf("expected 2 merged cross-workspace matches, got %#v", resp.Results)
	}
	dirs := map[string]bool{}
	for _, r := range resp.Results {
		dirs[r.Directory] = true
	}
	if !dirs["/repo-a"] || !dirs["/repo-b"] {
		t.Fatalf("expected results to retain originating directories, got %#v", resp.Results)
	}
}

func TestSearchRejectsFilesystemRootAndPreservesRootNormalize(t *testing.T) {
	svc := NewService(fixtureSource())
	if _, err := svc.Search(context.Background(), "/", "token", 5); err == nil {
		t.Fatal("expected filesystem root '/' to be rejected")
	}
	if _, err := svc.SearchDirectories(context.Background(), []string{"/"}, "token", 5); err == nil {
		t.Fatal("expected SearchDirectories with only '/' to be rejected")
	}
	if got := sessionstore.NormalizeComparePath("/"); got != "/" {
		t.Fatalf("NormalizeComparePath(\"/\") = %q, want \"/\"", got)
	}
}
