package auth

import (
	"path/filepath"
	"testing"
	"time"
)

func TestTokenStoreSaveAndLoad(t *testing.T) {
	tempDir := t.TempDir()
	store := &TokenStore{
		filePath: filepath.Join(tempDir, "auth.json"),
	}

	// 初始加载为空
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("unexpected error on initial load: %v", err)
	}
	if loaded != nil {
		t.Fatalf("expected nil auth, got %+v", loaded)
	}

	auth := &StoredAuth{
		DeviceToken: "hox_dt_test_token_123456",
		User: UserProfile{
			ID:       101,
			Email:    "developer@hoxi.ai",
			Nickname: "Hoxi Dev",
			Role:     "user",
		},
		ExpiresAt:      "2026-12-31T23:59:59Z",
		LastVerifiedAt: time.Now().UTC().Truncate(time.Second),
	}

	if err := store.Save(auth); err != nil {
		t.Fatalf("failed to save auth: %v", err)
	}

	loaded, err = store.Load()
	if err != nil {
		t.Fatalf("failed to reload auth: %v", err)
	}
	if loaded == nil {
		t.Fatal("expected non-nil loaded auth")
	}

	if loaded.DeviceToken != auth.DeviceToken {
		t.Errorf("expected token %s, got %s", auth.DeviceToken, loaded.DeviceToken)
	}
	if loaded.User.Email != auth.User.Email {
		t.Errorf("expected email %s, got %s", auth.User.Email, loaded.User.Email)
	}

	// 测试清空
	if err := store.Clear(); err != nil {
		t.Fatalf("failed to clear store: %v", err)
	}
	loaded, err = store.Load()
	if err != nil || loaded != nil {
		t.Fatalf("expected nil auth after clear, got %+v (err: %v)", loaded, err)
	}
}

func TestOfficialDomainsShareAccountCredentialsAndStayIsolatedFromOthers(t *testing.T) {
	store := &TokenStore{
		filePath: filepath.Join(t.TempDir(), "auth.json"),
	}

	// Sign in on https://hoxi.ai and also save isolated dev & custom credentials.
	if err := store.SaveForServer("https://hoxi.ai", &StoredAuth{
		DeviceToken:    "tok-official-1",
		User:           UserProfile{ID: 1, Email: "user@hoxi.ai", Nickname: "Alice"},
		LastVerifiedAt: time.Now().Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveForServer("http://127.0.0.1:5400", &StoredAuth{
		DeviceToken: "tok-dev",
		User:        UserProfile{ID: 2, Email: "dev@local.test"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveForServer("https://custom.example", &StoredAuth{
		DeviceToken: "tok-custom",
		User:        UserProfile{ID: 3, Email: "self@custom.example"},
	}); err != nil {
		t.Fatal(err)
	}

	// Switching to Chinese official domain https://hoxi.work reuses the unified account token.
	cnLoaded, err := store.LoadForServer("https://hoxi.work")
	if err != nil || cnLoaded == nil || cnLoaded.DeviceToken != "tok-official-1" || cnLoaded.ServerBaseURL != "https://hoxi.work" {
		t.Fatalf("expected https://hoxi.work to reuse https://hoxi.ai token, got %+v (err=%v)", cnLoaded, err)
	}

	// Untrusted / lookalike / non-HTTPS / unrelated domains must never load official credentials.
	for _, untrusted := range []string{
		"http://hoxi.work",
		"https://hoxi.work.evil.com",
		"https://hoxi.ai.evil.com",
		"https://other.example",
	} {
		got, loadErr := store.LoadForServer(untrusted)
		if loadErr != nil || got != nil {
			t.Fatalf("untrusted server %q unexpectedly loaded credentials: %+v (err=%v)", untrusted, got, loadErr)
		}
	}

	// Signing into a new account on https://hoxi.work replaces the shared official session on https://hoxi.ai too.
	if err := store.SaveForServer("https://hoxi.work", &StoredAuth{
		DeviceToken:    "tok-official-2",
		User:           UserProfile{ID: 9, Email: "bob@hoxi.work", Nickname: "Bob"},
		LastVerifiedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	aiLoaded, err := store.LoadForServer("https://hoxi.ai")
	if err != nil || aiLoaded == nil || aiLoaded.DeviceToken != "tok-official-2" || aiLoaded.User.Email != "bob@hoxi.work" {
		t.Fatalf("expected https://hoxi.ai to see refreshed official token, got %+v (err=%v)", aiLoaded, err)
	}

	// Logging out on https://hoxi.work clears both official domains while keeping dev & custom tokens intact.
	if err := store.ClearForServer("https://hoxi.work", "tok-official-2"); err != nil {
		t.Fatal(err)
	}
	if got, err := store.LoadForServer("https://hoxi.work"); err != nil || got != nil {
		t.Fatalf("expected https://hoxi.work cleared after logout, got %+v (err=%v)", got, err)
	}
	if got, err := store.LoadForServer("https://hoxi.ai"); err != nil || got != nil {
		t.Fatalf("expected https://hoxi.ai cleared after sibling official logout, got %+v (err=%v)", got, err)
	}
	if got, err := store.LoadForServer("http://127.0.0.1:5400"); err != nil || got == nil || got.DeviceToken != "tok-dev" {
		t.Fatalf("dev credential should survive official logout, got %+v (err=%v)", got, err)
	}
	if got, err := store.LoadForServer("https://custom.example"); err != nil || got == nil || got.DeviceToken != "tok-custom" {
		t.Fatalf("custom credential should survive official logout, got %+v (err=%v)", got, err)
	}
}

func TestNewServiceSeparatesAuthAndSiteBaseURL(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_OFFLINE", "1")
	t.Setenv("HOXI_SERVER_URL", "https://hoxi.work")
	t.Setenv("HOXI_AUTH_URL", "https://hoxi.ai")

	svc := NewService(nil)
	snap := svc.Snapshot()
	if snap.ServerBaseURL != "https://hoxi.ai" {
		t.Fatalf("Snapshot.ServerBaseURL = %q, want https://hoxi.ai", snap.ServerBaseURL)
	}
	if snap.SiteBaseURL != "https://hoxi.work" {
		t.Fatalf("Snapshot.SiteBaseURL = %q, want https://hoxi.work", snap.SiteBaseURL)
	}
}
