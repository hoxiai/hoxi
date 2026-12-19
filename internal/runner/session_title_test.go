package runner

import "testing"

func TestSessionTitleFromUserTextSkipsReferencedFoldersHeader(t *testing.T) {
	withBody := "Referenced folders:\n- `web/src/store/` (workspace folder)\n- `/Users/alice/Desktop/design specs` (external folder outside workspace)\n\n重构状态管理并补充单测"
	if got := sessionTitleFromUserText(withBody); got != "重构状态管理并补充单测" {
		t.Fatalf("expected title from user body, got %q", got)
	}

	foldersOnly := "Referenced folders:\n- `web/src/store/` (workspace folder)"
	if got := sessionTitleFromUserText(foldersOnly); got != "web/src/store/" {
		t.Fatalf("expected fallback title from first folder, got %q", got)
	}

	rootOnly := "Referenced folders:\n- `.` (workspace root: `/Users/alice/code/hoxi`)"
	if got := sessionTitleFromUserText(rootOnly); got != "hoxi" {
		t.Fatalf("expected workspace root basename fallback, got %q", got)
	}

	ordinary := "Referenced folders:\n- plain user bullet\n\nfollow-up"
	if got := sessionTitleFromUserText(ordinary); got != "Referenced folders:" {
		t.Fatalf("expected non-matching user prose to stay untouched, got %q", got)
	}
}
