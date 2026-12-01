package browser

import (
	"context"
	"testing"
)

func TestResolveHostScopeIsolatesSecondaryStoresFromDefaultScope(t *testing.T) {
	s := New()
	defer s.Close()
	s.SetDefaultWindowMode(true)
	s.SetProfileResolver(func(sessionID, _ string) string {
		switch sessionID {
		case "workstore_store-a", "workstore_default":
			return "default"
		case "workstore_store-b":
			return "store-b"
		default:
			return ""
		}
	})

	dir := t.TempDir()
	liveCtx, liveCancel := context.WithCancel(context.Background())
	defer liveCancel()

	defaultScope := &scope{
		service:   s,
		sessionID: "workstore_default",
		directory: dir,
		window:    true,
		browser:   liveCtx,
		gate:      make(chan struct{}, 1),
		ctx:       liveCtx,
		cancel:    func() {},
	}
	s.mu.Lock()
	s.scopes[scopeKey{directory: dir, session: "workstore_default"}] = defaultScope
	s.mu.Unlock()

	if got := s.resolveHostScope("workstore_store-a", dir, "store-a"); got != defaultScope {
		t.Fatalf("expected primary store-a (profile 'default') to resolve workstore_default, got %v", got)
	}
	if got := s.resolveHostScope("", dir, "store-a"); got != defaultScope {
		t.Fatalf("expected empty session with store-a to resolve workstore_default, got %v", got)
	}
	if got := s.resolveHostScope("workstore_store-b", dir, "store-b"); got != nil {
		t.Fatalf("expected secondary store-b NOT to fall back to store-a's workstore_default scope, got %v", got)
	}
	if got := s.resolveHostScope("", dir, "store-b"); got != nil {
		t.Fatalf("expected empty session with secondary store-b NOT to fall back to workstore_default, got %v", got)
	}

	// Explicitly store-bound scope must never be returned for a different storeID.
	defaultScope.env.StoreID = "store-a"
	if got := s.resolveHostScope("workstore_default", dir, "store-b"); got != nil {
		t.Fatalf("expected store-a-bound scope to be rejected for store-b, got %v", got)
	}

	// Canceled/dead browser contexts must be ignored so stale scopes cannot mask live ones.
	liveCancel()
	if got := s.resolveHostScope("workstore_default", dir, "store-a"); got != nil {
		t.Fatalf("expected dead browser context to be skipped by resolveHostScope, got %v", got)
	}

	//Clean up synthetic scope before s.Close() runs.
	s.mu.Lock()
	delete(s.scopes, scopeKey{directory: dir, session: "workstore_default"})
	s.mu.Unlock()
}

func TestParseExtensionStatePreservesTabs(t *testing.T) {
	st := parseExtensionState(map[string]any{
		"url":   "https://work.1688.com/",
		"title": "1688商家工作台",
		"tabID": "42",
		"tabs": []any{
			map[string]any{"id": "41", "url": "https://login.1688.com/member/signin.htm", "title": "阿里巴巴登录"},
			map[string]any{"id": "42", "url": "https://work.1688.com/", "title": "1688商家工作台"},
		},
	}, true)
	if st.Mode != "chrome" || !st.Manual || st.TabID != "42" || len(st.Tabs) != 2 {
		t.Fatalf("unexpected parsed extension state: %+v", st)
	}
	if st.Tabs[1].URL != "https://work.1688.com/" {
		t.Fatalf("expected second tab URL preserved, got %+v", st.Tabs[1])
	}

	single := parseExtensionState(map[string]any{
		"url":   "https://offer.1688.com/offer/manage.htm",
		"title": "商品管理",
		"tabID": "9",
	}, false)
	if len(single.Tabs) != 1 || single.Tabs[0].ID != "9" {
		t.Fatalf("expected fallback single tab slice, got %+v", single)
	}
}
