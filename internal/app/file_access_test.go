package app

import "testing"

func TestFileAccessDialogCopyRevealByOS(t *testing.T) {
	cases := []struct {
		goos      string
		wantVerb  string
		wantTitle string
	}{
		{goos: "darwin", wantVerb: "在访达中显示", wantTitle: "在访达中显示此受保护文件？"},
		{goos: "windows", wantVerb: "在文件资源管理器中显示", wantTitle: "在文件资源管理器中显示此受保护文件？"},
		{goos: "linux", wantVerb: "在文件管理器中显示", wantTitle: "在文件管理器中显示此受保护文件？"},
	}
	for _, tc := range cases {
		title, verb, _, allow, cancel := fileAccessDialogCopy("reveal", "zh-CN", tc.goos)
		if verb != tc.wantVerb || title != tc.wantTitle {
			t.Fatalf("goos=%s: got verb=%q title=%q, want verb=%q title=%q", tc.goos, verb, title, tc.wantVerb, tc.wantTitle)
		}
		if allow != "允许" || cancel != "取消" {
			t.Fatalf("goos=%s: unexpected zh-CN buttons allow=%q cancel=%q", tc.goos, allow, cancel)
		}
	}

	// Non-reveal zh-CN and en-US dialogs remain platform-neutral.
	title, verb, _, _, _ := fileAccessDialogCopy("reveal", "en-US", "windows")
	if verb != "reveal in the file manager" || title != "Reveal this protected file?" {
		t.Fatalf("en-US reveal: got verb=%q title=%q", verb, title)
	}
	title, verb, _, _, _ = fileAccessDialogCopy("open", "zh-CN", "windows")
	if verb != "用默认应用打开" || title != "用默认应用打开此受保护文件？" {
		t.Fatalf("zh-CN open: got verb=%q title=%q", verb, title)
	}
	title, verb, _, _, _ = fileAccessDialogCopy("read", "zh-CN", "windows")
	if verb != "读取" || title != "打开此受保护文件？" {
		t.Fatalf("zh-CN read: got verb=%q title=%q", verb, title)
	}
}
