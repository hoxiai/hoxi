package workspace

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func setupTestEnv(t *testing.T) string {
	t.Helper()
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	return homeDir
}

func mkdirTempProject(t *testing.T, base, name string) string {
	t.Helper()
	p := filepath.Join(base, name)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatalf("failed to mkdir %s: %v", p, err)
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil && resolved != "" {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(p)
}

func TestNormalizeWorkspaceIdentityColor(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"#abc", "#AABBCC"},
		{" #1f2 ", "#11FF22"},
		{"#5ea0f7", "#5EA0F7"},
		{"#AABBCC", "#AABBCC"},
		{"5ea0f7", ""},
		{"#1234", ""},
		{"#zzzzzz", ""},
	}
	for _, tc := range cases {
		if got := normalizeWorkspaceIdentityColor(tc.raw); got != tc.want {
			t.Errorf("normalizeWorkspaceIdentityColor(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestValidateWorkspaceFolders(t *testing.T) {
	homeDir := setupTestEnv(t)
	projA := mkdirTempProject(t, homeDir, "proj-a")
	projB := mkdirTempProject(t, homeDir, "proj-b")

	// Create a regular file (should be ignored)
	filePath := filepath.Join(homeDir, "file.txt")
	if err := os.WriteFile(filePath, []byte("hi"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	// Empty input -> error
	if _, err := validateWorkspaceFolders(nil); err == nil {
		t.Fatal("expected error for empty folders input")
	}

	// Only non-existent or file inputs -> error
	if _, err := validateWorkspaceFolders([]workspaceFolderInput{
		{Path: "   "},
		{Path: filepath.Join(homeDir, "does-not-exist")},
		{Path: filePath},
	}); err == nil {
		t.Fatal("expected error when no valid directories remain")
	}

	// Root or home directory -> error
	if _, err := validateWorkspaceFolders([]workspaceFolderInput{{Path: "/"}}); err == nil {
		t.Fatal("expected error for root directory")
	}
	if _, err := validateWorkspaceFolders([]workspaceFolderInput{{Path: homeDir}}); err == nil {
		t.Fatal("expected error for home directory")
	}

	// Deduplication and primary promotion when IsPrimary is false on all inputs
	got, err := validateWorkspaceFolders([]workspaceFolderInput{
		{Path: projA, IsPrimary: false},
		{Path: projA, IsPrimary: true}, // duplicate should be skipped
		{Path: projB, IsPrimary: false},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 || !got[0].IsPrimary || got[0].Path != projA || got[1].IsPrimary || got[1].Path != projB {
		t.Fatalf("unexpected validated folders: %+v", got)
	}

	// Explicit primary on second folder moves it to index 0
	got2, err := validateWorkspaceFolders([]workspaceFolderInput{
		{Path: projA, IsPrimary: false},
		{Path: projB, IsPrimary: true},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got2) != 2 || got2[0].Path != projB || !got2[0].IsPrimary || got2[1].Path != projA || got2[1].IsPrimary {
		t.Fatalf("expected projB to be primary at index 0, got %+v", got2)
	}
}

func TestCleanValidProjectDirAndResolveInitialRootDir(t *testing.T) {
	homeDir := setupTestEnv(t)
	projA := mkdirTempProject(t, homeDir, "proj-alpha")
	appBundleDir := mkdirTempProject(t, homeDir, "Hoxi.app/Contents/MacOS")
	defaultWsDir := mkdirTempProject(t, homeDir, ".hoxi/workspaces/default")
	winInstallDir := mkdirTempProject(t, homeDir, "AppData/Local/Programs/Hoxi")

	if got := CleanValidProjectDir("/"); got != "" {
		t.Fatalf("expected / to be rejected, got %q", got)
	}
	if got := CleanValidProjectDir(homeDir); got != "" {
		t.Fatalf("expected homeDir to be rejected, got %q", got)
	}
	if got := CleanValidProjectDir(appBundleDir); got != "" {
		t.Fatalf("expected .app/Contents path to be rejected, got %q", got)
	}
	if got := CleanValidProjectDir(defaultWsDir); got != "" {
		t.Fatalf("expected .hoxi/workspaces/default path to be rejected, got %q", got)
	}
	if got := CleanValidProjectDir(winInstallDir); got != "" {
		t.Fatalf("expected AppData/Local/Programs/Hoxi path to be rejected, got %q", got)
	}
	if got := CleanValidProjectDir(projA); got != projA {
		t.Fatalf("expected %q to be valid, got %q", projA, got)
	}

	// With no saved workspaces, ResolveInitialRootDir("/") should return ""
	if got := ResolveInitialRootDir("/"); got != "" {
		t.Fatalf("expected empty rootDir when no workspaces saved and candidate is /, got %q", got)
	}
	// Seeding with defaultWsDir or winInstallDir must not create a workspace
	if s := NewStore(defaultWsDir); len(s.List()) != 0 {
		t.Fatalf("expected NewStore(defaultWsDir) not to seed a workspace, got %+v", s.List())
	}
	if s := NewStore(winInstallDir); len(s.List()) != 0 {
		t.Fatalf("expected NewStore(winInstallDir) not to seed a workspace, got %+v", s.List())
	}

	// Seed a workspace and verify ResolveInitialRootDir("/") falls back to projA
	_ = NewStore(projA)
	if got := ResolveInitialRootDir("/"); got != projA {
		t.Fatalf("expected ResolveInitialRootDir(/) to fall back to %q, got %q", projA, got)
	}
	if got := ResolveInitialRootDir(homeDir); got != projA {
		t.Fatalf("expected ResolveInitialRootDir(homeDir) to fall back to %q, got %q", projA, got)
	}
}

func TestStoreLifecycleAndPersistence(t *testing.T) {
	homeDir := setupTestEnv(t)
	seedDir := mkdirTempProject(t, homeDir, "seed-project")
	projB := mkdirTempProject(t, homeDir, "alpha-project")
	projC := mkdirTempProject(t, homeDir, "beta-project")

	// 1. NewStore seeds from seedDir and writes ~/.hoxi/workspaces.json
	store := NewStore(seedDir)
	list := store.List()
	if len(list) != 1 {
		t.Fatalf("expected 1 seeded workspace, got %d", len(list))
	}
	if list[0].Name != "seed-project" || list[0].Color != defaultWorkspaceIdentityColor {
		t.Fatalf("unexpected seeded workspace: %+v", list[0])
	}

	// 2. Create with duplicate name resolution & custom short hex color
	ws1, err := store.Create(saveWorkspaceRequest{
		Name:    "seed-project", // collides with seeded workspace
		Color:   "#f0a",
		Folders: []workspaceFolderInput{{Path: projB, IsPrimary: true}},
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if ws1.Name != "seed-project (2)" {
		t.Fatalf("expected duplicate name 'seed-project (2)', got %q", ws1.Name)
	}
	if ws1.Color != "#FF00AA" {
		t.Fatalf("expected normalized color #FF00AA, got %q", ws1.Color)
	}

	// 3. Reload from disk should preserve existing workspaces without re-seeding
	reloaded := NewStore(projC)
	if len(reloaded.List()) != 2 {
		t.Fatalf("expected 2 workspaces after reload, got %d", len(reloaded.List()))
	}

	// 4. Update existing workspace by ID (keep existing folder ID, keep existing color when omitted)
	origFolderID := ws1.Folders[0].ID
	updated, err := store.Update(ws1.ID, saveWorkspaceRequest{
		Name:  "seed-project (2)", // self-collision should not increment suffix
		Color: "",
		Folders: []workspaceFolderInput{
			{Path: projB, IsPrimary: true},
			{Path: projC, IsPrimary: false},
		},
	})
	if err != nil {
		t.Fatalf("Update by ID failed: %v", err)
	}
	if updated.ID != ws1.ID || updated.Name != "seed-project (2)" || updated.Color != "#FF00AA" {
		t.Fatalf("unexpected updated metadata: %+v", updated)
	}
	if len(updated.Folders) != 2 || updated.Folders[0].ID != origFolderID {
		t.Fatalf("expected original folder ID %q to be preserved, got %+v", origFolderID, updated.Folders)
	}

	// 5. Update by folder path & upsert when ID does not match
	byPath, err := store.Update(projC, saveWorkspaceRequest{
		Name:    "Renamed Via Path",
		Folders: []workspaceFolderInput{{Path: projB, IsPrimary: true}},
	})
	if err != nil || byPath.ID != ws1.ID || byPath.Name != "Renamed Via Path" {
		t.Fatalf("Update by folder path failed: %+v, err=%v", byPath, err)
	}

	upserted, err := store.Update("non-existent-id", saveWorkspaceRequest{
		Name:    "Upserted",
		Folders: []workspaceFolderInput{{Path: projC, IsPrimary: true}},
	})
	if err != nil || upserted.Name != "Upserted" {
		t.Fatalf("Update upsert failed: %+v, err=%v", upserted, err)
	}
	if _, err := store.Update("   ", saveWorkspaceRequest{}); err == nil {
		t.Fatal("expected error for empty update ID")
	}

	// 6. Remove and ListDismissed
	if removed, err := store.Remove("   "); removed || err != nil {
		t.Fatalf("expected false when removing empty target, got %v, %v", removed, err)
	}
	if removed, err := store.Remove(upserted.ID); !removed || err != nil {
		t.Fatalf("expected true when removing existing workspace by ID, got %v, %v", removed, err)
	}
	dismissed := store.ListDismissed()
	if len(dismissed) == 0 {
		t.Fatal("expected dismissed list to contain removed workspace ID and paths")
	}

	// Re-creating workspace with projC should clear projC from dismissed list
	_, err = store.Create(saveWorkspaceRequest{
		Folders: []workspaceFolderInput{{Path: projC, IsPrimary: true}},
	})
	if err != nil {
		t.Fatalf("re-create failed: %v", err)
	}
	for _, d := range store.ListDismissed() {
		if comparableFolderPath(d) == comparableFolderPath(projC) {
			t.Fatalf("expected %q to be removed from dismissed list upon re-create", projC)
		}
	}
}

func TestWorkspaceHTTPHandlers(t *testing.T) {
	homeDir := setupTestEnv(t)
	projA := mkdirTempProject(t, homeDir, "http-proj-a")
	projB := mkdirTempProject(t, homeDir, "http-proj-b")

	store := NewStore("")
	mux := http.NewServeMux()
	store.RegisterRoutes(mux)

	// 1. GET /api/hoxi/workspaces (initially empty)
	req := httptest.NewRequest(http.MethodGet, "/api/hoxi/workspaces", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, want 200", rec.Code)
	}

	// 2. POST /api/hoxi/workspaces (valid)
	postBody, _ := json.Marshal(saveWorkspaceRequest{
		Name:    "HTTP Workspace",
		Color:   "#123456",
		Folders: []workspaceFolderInput{{Path: projA, IsPrimary: true}},
	})
	req = httptest.NewRequest(http.MethodPost, "/api/hoxi/workspaces", bytes.NewReader(postBody))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var created workspaceProfile
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created: %v", err)
	}

	// 3. POST /api/hoxi/workspaces (bad JSON & invalid folders)
	req = httptest.NewRequest(http.MethodPost, "/api/hoxi/workspaces", bytes.NewBufferString("{bad"))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad JSON on POST, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/hoxi/workspaces", bytes.NewBufferString(`{"folders":[]}`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty folders on POST, got %d", rec.Code)
	}

	// 4. PUT /api/hoxi/workspaces/{id}
	putBody, _ := json.Marshal(saveWorkspaceRequest{
		Name:    "Updated HTTP Workspace",
		Folders: []workspaceFolderInput{{Path: projB, IsPrimary: true}},
	})
	req = httptest.NewRequest(http.MethodPut, "/api/hoxi/workspaces/"+created.ID, bytes.NewReader(putBody))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// PUT with invalid JSON
	req = httptest.NewRequest(http.MethodPut, "/api/hoxi/workspaces/"+created.ID, bytes.NewBufferString("invalid"))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid PUT JSON, got %d", rec.Code)
	}

	// PUT without ID in path or body
	req = httptest.NewRequest(http.MethodPut, "/api/hoxi/workspaces", bytes.NewBufferString(`{"folders":[]}`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing ID on PUT, got %d", rec.Code)
	}

	// 5. DELETE /api/hoxi/workspaces/{id}
	req = httptest.NewRequest(http.MethodDelete, "/api/hoxi/workspaces/"+created.ID, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var delResp struct {
		OK      bool `json:"ok"`
		Deleted bool `json:"deleted"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &delResp); err != nil || !delResp.OK || !delResp.Deleted {
		t.Fatalf("unexpected DELETE response: %+v, err=%v", delResp, err)
	}

	// DELETE via query param ?path=
	req = httptest.NewRequest(http.MethodDelete, "/api/hoxi/workspaces?path="+projB, nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE by query param status = %d", rec.Code)
	}

	// 6. Method Not Allowed
	req = httptest.NewRequest(http.MethodOptions, "/api/hoxi/workspaces", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for OPTIONS, got %d", rec.Code)
	}
}

func TestCorruptStoreIsBackedUpNotOverwritten(t *testing.T) {
	homeDir := setupTestEnv(t)
	seed := mkdirTempProject(t, homeDir, "seed")
	path := userHoxiWorkspacesPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	corrupt := []byte("{not json")
	if err := os.WriteFile(path, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	store := NewStore(seed)
	if len(store.List()) != 1 {
		t.Fatalf("expected an in-memory seed after backup, got %+v", store.List())
	}
	backups, _ := filepath.Glob(path + ".corrupt-*")
	if len(backups) != 1 {
		t.Fatalf("expected one corrupt backup, got %v", backups)
	}
	raw, err := os.ReadFile(backups[0])
	if err != nil || !bytes.Equal(raw, corrupt) {
		t.Fatalf("backup content = %q, %v", raw, err)
	}
}

func TestPersistIsAtomicAndRollsBackOnFailure(t *testing.T) {
	homeDir := setupTestEnv(t)
	a := mkdirTempProject(t, homeDir, "proj-a")
	b := mkdirTempProject(t, homeDir, "proj-b")
	store := NewStore("")
	if _, err := store.Create(saveWorkspaceRequest{Folders: []workspaceFolderInput{{Path: a, IsPrimary: true}}}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(userHoxiWorkspacesPath())
	if leftovers, _ := filepath.Glob(filepath.Join(dir, "workspaces.json.tmp-*")); len(leftovers) != 0 {
		t.Fatalf("temp files left behind: %v", leftovers)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if _, err := store.Create(saveWorkspaceRequest{Folders: []workspaceFolderInput{{Path: b, IsPrimary: true}}}); err == nil {
		t.Skip("directory permissions are not enforced for this user")
	}
	if len(store.List()) != 1 {
		t.Fatalf("failed save must roll back memory, got %+v", store.List())
	}
}

func TestWorkspaceSurfaceIsolationAndPrimaryRootDir(t *testing.T) {
	homeDir := setupTestEnv(t)
	workDir := mkdirTempProject(t, homeDir, "work-ops")
	hiddenWorkDir := mkdirTempProject(t, homeDir, "work-hidden")
	codeDir := mkdirTempProject(t, homeDir, "code-repo")

	store := NewStore("")
	wsWork, err := store.Create(saveWorkspaceRequest{
		Name:    "Ops Work",
		Surface: "work",
		Folders: []workspaceFolderInput{{Path: workDir, IsPrimary: true}},
	})
	if err != nil {
		t.Fatalf("Create work workspace: %v", err)
	}
	if wsWork.Surface != "work" {
		t.Fatalf("expected Surface='work', got %q", wsWork.Surface)
	}
	if got := store.PrimaryRootDir(""); got != "" {
		t.Fatalf("PrimaryRootDir must skip work workspaces when no code workspace exists, got %q", got)
	}

	// Update without specifying Surface preserves existing Surface="work".
	updatedWork, err := store.Update(wsWork.ID, saveWorkspaceRequest{
		Name:    "Ops Work Renamed",
		Folders: []workspaceFolderInput{{Path: workDir, IsPrimary: true}},
	})
	if err != nil {
		t.Fatalf("Update work workspace: %v", err)
	}
	if updatedWork.Surface != "work" {
		t.Fatalf("expected Surface='work' preserved on update, got %q", updatedWork.Surface)
	}

	// EnsureProjectForDirectoryWithSurface registers hidden work project and promoting it keeps surface="work".
	hidID, err := store.EnsureProjectForDirectoryWithSurface(hiddenWorkDir, "work")
	if err != nil || hidID == "" {
		t.Fatalf("EnsureProjectForDirectoryWithSurface failed: id=%q err=%v", hidID, err)
	}
	if got := store.PrimaryRootDir(""); got != "" {
		t.Fatalf("PrimaryRootDir must skip hidden work project, got %q", got)
	}
	promoted, err := store.Create(saveWorkspaceRequest{
		Name:    "Promoted Work",
		Folders: []workspaceFolderInput{{Path: hiddenWorkDir, IsPrimary: true}},
	})
	if err != nil {
		t.Fatalf("Promote hidden work workspace: %v", err)
	}
	if promoted.ID != hidID || promoted.Surface != "work" {
		t.Fatalf("expected promoted workspace to keep ID %q and Surface 'work', got %+v", hidID, promoted)
	}

	// Creating a code workspace makes PrimaryRootDir return codeDir.
	wsCode, err := store.Create(saveWorkspaceRequest{
		Name:    "Code Repo",
		Surface: "code",
		Folders: []workspaceFolderInput{{Path: codeDir, IsPrimary: true}},
	})
	if err != nil {
		t.Fatalf("Create code workspace: %v", err)
	}
	if wsCode.Surface != "code" {
		t.Fatalf("expected Surface='code', got %q", wsCode.Surface)
	}
	if got := store.PrimaryRootDir(""); got != codeDir {
		t.Fatalf("expected PrimaryRootDir to return codeDir %q, got %q", codeDir, got)
	}
}

func TestWorkspaceArchiveRestoreAndPersistence(t *testing.T) {
	homeDir := setupTestEnv(t)
	projA := mkdirTempProject(t, homeDir, "proj-archive-a")
	projExtra := mkdirTempProject(t, homeDir, "proj-archive-extra")
	projB := mkdirTempProject(t, homeDir, "proj-archive-b")
	unsavedDir := mkdirTempProject(t, homeDir, "proj-unsaved")

	store := NewStore("")
	wsA, err := store.Create(saveWorkspaceRequest{
		Name:  "Alpha",
		Color: "#34D399",
		Folders: []workspaceFolderInput{
			{Path: projA, IsPrimary: true},
			{Path: projExtra, IsPrimary: false},
		},
	})
	if err != nil {
		t.Fatalf("Create wsA: %v", err)
	}
	wsB, err := store.Create(saveWorkspaceRequest{
		Name: "Beta",
		Folders: []workspaceFolderInput{
			{Path: projB, IsPrimary: true},
			{Path: projA, IsPrimary: false},
		},
	})
	if err != nil {
		t.Fatalf("Create wsB: %v", err)
	}

	// Archive wsA by primary path: only wsA is archived, wsB (which lists projA as secondary) stays active.
	archivedA, err := store.SetArchived(projA, true, "code")
	if err != nil {
		t.Fatalf("SetArchived(projA, true): %v", err)
	}
	if archivedA.ID != wsA.ID || !archivedA.Archived || archivedA.ArchivedAt == "" {
		t.Fatalf("unexpected archived wsA: %+v", archivedA)
	}
	if len(archivedA.Folders) != 2 || archivedA.Name != "Alpha" || archivedA.Color != "#34D399" {
		t.Fatalf("archive must preserve name/color/folders, got %+v", archivedA)
	}
	if !store.IsArchived(wsA.ID) || !store.IsArchived(projA) {
		t.Fatalf("expected wsA and projA to report IsArchived=true")
	}
	if store.IsArchived(wsB.ID) || store.IsArchived(projB) {
		t.Fatalf("wsB must remain active when wsA is archived")
	}

	// PrimaryRootDir and AllProjectRoots skip archived wsA, while session attribution keeps wsA's ID.
	if got := store.PrimaryRootDir(""); got != projB {
		t.Fatalf("PrimaryRootDir = %q, want %q", got, projB)
	}
	for _, root := range store.AllProjectRoots() {
		if root == projExtra {
			t.Fatalf("AllProjectRoots must exclude archived workspace folders, got %v", store.AllProjectRoots())
		}
	}
	if resolvedID, ok := store.ProjectIDForDirectory(projA); !ok || resolvedID != wsA.ID {
		t.Fatalf("ProjectIDForDirectory(projA) = (%q, %v), want (%q, true)", resolvedID, ok, wsA.ID)
	}
	if canonID, ok := store.CanonicalProjectID(wsA.ID); !ok || canonID != wsA.ID {
		t.Fatalf("CanonicalProjectID(wsA) = (%q, %v), want (%q, true)", canonID, ok, wsA.ID)
	}

	// Editing an archived workspace preserves its archived state.
	editedArchived, err := store.Update(wsA.ID, saveWorkspaceRequest{
		Name:  "Alpha Archived",
		Color: "#34D399",
		Folders: []workspaceFolderInput{
			{ID: archivedA.Folders[0].ID, Path: projA, IsPrimary: true},
			{ID: archivedA.Folders[1].ID, Path: projExtra, IsPrimary: false},
		},
	})
	if err != nil {
		t.Fatalf("Update archived wsA: %v", err)
	}
	if !editedArchived.Archived || editedArchived.ArchivedAt != archivedA.ArchivedAt {
		t.Fatalf("Update must preserve archived metadata, got %+v", editedArchived)
	}

	// Persistence across reload.
	reloaded := NewStore("")
	if !reloaded.IsArchived(wsA.ID) || reloaded.PrimaryRootDir("") != projB {
		t.Fatalf("reloaded store lost archived state: archived=%v primary=%q", reloaded.IsArchived(wsA.ID), reloaded.PrimaryRootDir(""))
	}

	// Archiving an unsaved directory with an existing hidden project promotes its ID cleanly.
	hiddenID, err := reloaded.EnsureProjectForDirectory(unsavedDir)
	if err != nil || hiddenID == "" {
		t.Fatalf("EnsureProjectForDirectory(unsavedDir): %v", err)
	}
	archivedUnsaved, err := reloaded.SetArchived(unsavedDir, true, "code")
	if err != nil {
		t.Fatalf("SetArchived(unsavedDir, true): %v", err)
	}
	if archivedUnsaved.ID != hiddenID || archivedUnsaved.Hidden || !archivedUnsaved.Archived {
		t.Fatalf("expected archived unsaved dir to promote hidden ID %q, got %+v", hiddenID, archivedUnsaved)
	}

	// Re-creating a workspace on an archived primary folder restores it in place preserving ID & name.
	reactivated, err := reloaded.Create(saveWorkspaceRequest{
		Folders: []workspaceFolderInput{{Path: projA, IsPrimary: true}},
	})
	if err != nil {
		t.Fatalf("Create on archived primary folder: %v", err)
	}
	if reactivated.ID != wsA.ID || reactivated.Archived || reactivated.ArchivedAt != "" {
		t.Fatalf("expected Create on archived primary folder to restore wsA %q, got %+v", wsA.ID, reactivated)
	}
	if reactivated.Name != "Alpha Archived" {
		t.Fatalf("expected restored workspace to preserve custom name when input name is blank, got %q", reactivated.Name)
	}

	// HTTP /api/hoxi/workspaces/archive endpoint: archive, unarchive, method guard, and invalid input.
	mux := http.NewServeMux()
	reloaded.RegisterRoutes(mux)

	badMethod := httptest.NewRecorder()
	mux.ServeHTTP(badMethod, httptest.NewRequest(http.MethodGet, "/api/hoxi/workspaces/archive", nil))
	if badMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/hoxi/workspaces/archive = %d, want 405", badMethod.Code)
	}

	archiveReq := httptest.NewRequest(http.MethodPost, "/api/hoxi/workspaces/archive",
		bytes.NewBufferString(`{"id":"`+wsB.ID+`","archived":true}`))
	archiveRec := httptest.NewRecorder()
	mux.ServeHTTP(archiveRec, archiveReq)
	if archiveRec.Code != http.StatusOK {
		t.Fatalf("POST /api/hoxi/workspaces/archive (archive) = %d: %s", archiveRec.Code, archiveRec.Body.String())
	}
	var gotArchived workspaceProfile
	if err := json.Unmarshal(archiveRec.Body.Bytes(), &gotArchived); err != nil || !gotArchived.Archived {
		t.Fatalf("unexpected archive response: %s (err=%v)", archiveRec.Body.String(), err)
	}

	restoreReq := httptest.NewRequest(http.MethodPost, "/api/hoxi/workspaces/archive",
		bytes.NewBufferString(`{"id":"`+wsB.ID+`","archived":false}`))
	restoreRec := httptest.NewRecorder()
	mux.ServeHTTP(restoreRec, restoreReq)
	if restoreRec.Code != http.StatusOK {
		t.Fatalf("POST /api/hoxi/workspaces/archive (restore) = %d: %s", restoreRec.Code, restoreRec.Body.String())
	}
	var gotRestored workspaceProfile
	if err := json.Unmarshal(restoreRec.Body.Bytes(), &gotRestored); err != nil || gotRestored.Archived || gotRestored.ArchivedAt != "" {
		t.Fatalf("unexpected restore response: %s (err=%v)", restoreRec.Body.String(), err)
	}

	missingReq := httptest.NewRequest(http.MethodPost, "/api/hoxi/workspaces/archive",
		bytes.NewBufferString(`{"id":"ws_nonexistent","archived":false}`))
	missingRec := httptest.NewRecorder()
	mux.ServeHTTP(missingRec, missingReq)
	if missingRec.Code != http.StatusBadRequest {
		t.Fatalf("POST restore nonexistent = %d, want 400", missingRec.Code)
	}
}

func TestWorkspaceArchiveNoDuplicatePreservesSecondaryAndSkipsHiddenRestore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))

	projA := filepath.Join(t.TempDir(), "proj-a")
	projExtra := filepath.Join(t.TempDir(), "proj-extra")
	projHidden := filepath.Join(t.TempDir(), "proj-hidden")
	for _, d := range []string{projA, projExtra, projHidden} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	store := NewStore("")
	archivedTrue := true
	ws1, err := store.Create(saveWorkspaceRequest{
		Name: "Multi",
		Folders: []workspaceFolderInput{
			{Path: projA, IsPrimary: true},
			{Path: projExtra, IsPrimary: false},
		},
		Archived: &archivedTrue,
	})
	if err != nil {
		t.Fatalf("create archived ws1: %v", err)
	}
	// Second archived Create on the same primary folder must reuse ws1, never create a duplicate.
	ws1Again, err := store.Create(saveWorkspaceRequest{
		Name:     "Multi",
		Folders:  []workspaceFolderInput{{Path: projA, IsPrimary: true}},
		Archived: &archivedTrue,
	})
	if err != nil || ws1Again.ID != ws1.ID || len(ws1Again.Folders) != 2 {
		t.Fatalf("expected archived Create to reuse ws1 with both folders, got id=%q folders=%d err=%v", ws1Again.ID, len(ws1Again.Folders), err)
	}
	// Restoring via single-folder Create must preserve secondary folders.
	restored, err := store.Create(saveWorkspaceRequest{
		Folders: []workspaceFolderInput{{Path: projA, IsPrimary: true}},
	})
	if err != nil || restored.ID != ws1.ID || restored.Archived || len(restored.Folders) != 2 {
		t.Fatalf("expected single-folder Create restore to preserve secondary folders, got %+v err=%v", restored, err)
	}
	// Unarchiving an internal Hidden project must fail instead of promoting it.
	if _, err := store.EnsureProjectForDirectory(projHidden); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetArchived(projHidden, false, ""); err == nil {
		t.Fatal("expected SetArchived(hiddenDir, false) to fail instead of promoting hidden project")
	}
}
