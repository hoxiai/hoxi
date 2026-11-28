package attachment

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBuildPureGoPDFUnicodeNoQuestionMarkReplacement(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sample := strings.Join([]string{
		"2026 Q4 经营报告 — 财务汇总",
		"核心指标达成率 115%，净利润 ¥128万（同比 +32%）",
		"European: Café naïve über €99 • Résumé",
		"Multilingual: 日本語テスト / 한국어 테스트 / 🚀",
	}, "\n")

	pdfBytes := buildPureGoPDF(sample)
	if !isValidPDFBytes(pdfBytes) {
		t.Fatalf("buildPureGoPDF produced invalid PDF header/length (%d bytes)", len(pdfBytes))
	}
	if !bytes.Contains(pdfBytes, []byte("/Subtype /Type0")) ||
		!bytes.Contains(pdfBytes, []byte("/Encoding /UniGB-UTF16-H")) ||
		!bytes.Contains(pdfBytes, []byte("/ToUnicode")) {
		t.Fatalf("expected Type0 Unicode font and ToUnicode CMap in pure-Go Unicode PDF")
	}
	if !bytes.Contains(pdfBytes, []byte("%%EOF")) {
		t.Fatalf("expected PDF %%EOF trailer")
	}

	pdfPath := filepath.Join(dir, "unicode_pure_go.pdf")
	if err := os.WriteFile(pdfPath, pdfBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	extracted := extractPDFTextPureGo(pdfPath)
	if strings.Contains(extracted, "?") {
		t.Fatalf("pure-Go Unicode PDF replaced non-ASCII text with '?':\n%s", extracted)
	}
	for _, want := range []string{
		"2026 Q4 经营报告",
		"财务汇总",
		"核心指标达成率 115%，净利润",
		"¥128万（同比 +32%）",
		"Café naïve über €99 • Résumé",
		"日本語テスト",
		"한국어 테스트",
		"🚀",
	} {
		if !strings.Contains(extracted, want) {
			t.Fatalf("extractPDFTextPureGo missing %q in:\n%s", want, extracted)
		}
	}

	// On macOS, also verify Quartz PDFDocument parses our pure-Go Unicode PDF cleanly.
	if runtime.GOOS == "darwin" {
		macText := extractPDFText(pdfPath)
		for _, want := range []string{"经营报告", "核心指标达成率", "Café naïve über", "日本語テスト", "한국어 테스트"} {
			if !strings.Contains(macText, want) {
				t.Fatalf("macOS PDFDocument failed to extract %q from pure-Go Unicode PDF:\n%s", want, macText)
			}
		}
	}
}

func TestBuildPureGoPDFWrapsLongCJKAndPaginates(t *testing.T) {
	t.Parallel()
	// 100 CJK chars (200 display units) must wrap into 3 lines under maxUnits=85.
	longCJK := strings.Repeat("中", 100)
	wrapped := wrapPDFLines(longCJK, 85)
	if len(wrapped) < 3 {
		t.Fatalf("expected 100 CJK runes to wrap into >=3 lines, got %d", len(wrapped))
	}
	for i, line := range wrapped {
		if len([]rune(line)) > 43 {
			t.Fatalf("line %d has %d CJK runes, exceeds A4 margin budget", i, len([]rune(line)))
		}
	}

	// 60 lines should produce 2 PDF pages (>48 lines per page).
	var multi strings.Builder
	for i := 0; i < 60; i++ {
		multi.WriteString("第行测试文本\n")
	}
	pdfBytes := buildPureGoPDF(multi.String())
	if !bytes.Contains(pdfBytes, []byte("/Count 2")) {
		t.Fatalf("expected 2-page PDF for 60 lines")
	}
}

func TestWritePDFFileUnicodeRoundTrip(t *testing.T) {
	t.Parallel()
	pdfPath := filepath.Join(t.TempDir(), "cjk_report.pdf")
	if err := WritePDFFile(pdfPath, "年度经营简报", "第一季度达成目标，无乱码输出。"); err != nil {
		t.Fatalf("WritePDFFile failed: %v", err)
	}
	got := ExtractFileText(pdfPath, 4000)
	if !strings.Contains(got, "年度经营简报") || !strings.Contains(got, "第一季度达成目标") {
		t.Fatalf("WritePDFFile CJK roundtrip failed, extracted:\n%s", got)
	}
	if strings.Contains(got, "?") {
		t.Fatalf("WritePDFFile produced '?' replacement in:\n%s", got)
	}
}

func TestBuildPDFPrintHTMLOfflineAndEscaped(t *testing.T) {
	t.Parallel()
	doc := buildPDFPrintHTML("标题 <script>alert(1)</script> & 测试")
	if !strings.Contains(doc, `default-src 'none'`) {
		t.Fatalf("expected offline CSP default-src 'none' in print HTML")
	}
	if strings.Contains(doc, "<script>alert(1)</script>") {
		t.Fatalf("raw script tag was not HTML-escaped")
	}
	if !strings.Contains(doc, "&lt;script&gt;alert(1)&lt;/script&gt;") || !strings.Contains(doc, "标题") || !strings.Contains(doc, "测试") {
		t.Fatalf("unexpected print HTML output:\n%s", doc)
	}
}

func TestFindPDFBrowserBinIn(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	edgePath := filepath.Join(root, "Microsoft", "Edge", "Application", "msedge.exe")
	if err := os.MkdirAll(filepath.Dir(edgePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(edgePath, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := findPDFBrowserBinIn([]string{root}, nil); got != edgePath {
		t.Fatalf("findPDFBrowserBinIn = %q, want %q", got, edgePath)
	}
	if got := findPDFBrowserBinIn([]string{t.TempDir()}, func(name string) (string, error) {
		if name == "chrome" {
			return "/fake/chrome.exe", nil
		}
		return "", os.ErrNotExist
	}); got != "/fake/chrome.exe" {
		t.Fatalf("findPDFBrowserBinIn lookPath fallback = %q, want /fake/chrome.exe", got)
	}
	if got := findPDFBrowserBinIn([]string{t.TempDir()}, func(string) (string, error) {
		return "", os.ErrNotExist
	}); got != "" {
		t.Fatalf("findPDFBrowserBinIn missing = %q, want empty", got)
	}
}

func TestExtractPDFTextPureGoDoesNotTruncateOnETInLiteralStrings(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sample := strings.Join([]string{
		"GET /api/v1/SECRET?mode=RESET",
		"SET NET_TIMEOUT=30 RETURN DETAIL",
		"Nested (BT ET) and escaped ) markers",
		"FINAL LINE MUST SURVIVE AFTER ET WORDS",
	}, "\n")

	pdfBytes := buildPureGoPDF(sample)
	pdfPath := filepath.Join(dir, "ascii_et_words.pdf")
	if err := os.WriteFile(pdfPath, pdfBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	extracted := extractPDFTextPureGo(pdfPath)
	for _, want := range []string{
		"GET /api/v1/SECRET?mode=RESET",
		"SET NET_TIMEOUT=30 RETURN DETAIL",
		"Nested (BT ET) and escaped ) markers",
		"FINAL LINE MUST SURVIVE AFTER ET WORDS",
	} {
		if !strings.Contains(extracted, want) {
			t.Fatalf("extractPDFTextPureGo truncated or lost %q in:\n%s", want, extracted)
		}
	}
}

func TestExtractPDFTextObjectsRespectsOperatorsCommentsNamesAndDicts(t *testing.T) {
	t.Parallel()
	stream := []byte(strings.Join([]string{
		"% comment mentioning BT before real text object",
		"/BTFont 12 Tf",
		"<< /ActualText (BT ignored inside dict) >>",
		"BT",
		"/SET 10 Tf",
		"(Line1 GET SET NET)Tj",
		"% comment containing ET must not close text object",
		"0 -14 Td",
		"<< /Note (ET inside dict) >>",
		"[(Line2 ) -10 (RETURN DETAIL \\(ET\\))]TJ",
		"T*",
		"(Line3 SECRET AFTER TSTAR)Tj",
		"ET",
		"BT",
		"(SecondBlock OK)Tj",
		"ET",
	}, "\n"))

	var out strings.Builder
	extractPDFTextObjects(stream, &pdfTextContext{toUnicode: map[string]string{}}, &out)
	got := out.String()
	for _, want := range []string{
		"Line1 GET SET NET",
		"Line2 RETURN DETAIL (ET)",
		"Line3 SECRET AFTER TSTAR",
		"SecondBlock OK",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("extractPDFTextObjects missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "ignored inside dict") || strings.Contains(got, "ET inside dict") {
		t.Fatalf("extractPDFTextObjects leaked dictionary string into text:\n%s", got)
	}
}

func TestExtractPDFTextObjectsSkipsInlineImageData(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, image string }{
		{"literal-string byte", "BI /W 1 /H 1 /BPC 8 /CS /G ID (\nEI"},
		{"embedded end marker", "BI /Width 6 /Height 1 /BitsPerComponent 8 /ColorSpace /DeviceGray ID ( EI <\nEI"},
		{"filtered hex image", "BI /W 1 /H 1 /BPC 8 /CS /G /F /AHx ID 28>\nEI"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := []byte("BT /F1 12 Tf (Before) Tj ET\nq " + tc.image + " Q\nBT /F1 12 Tf (Visible text) Tj ET")
			var out strings.Builder
			extractPDFTextObjects(stream, &pdfTextContext{}, &out)
			if got := out.String(); got != "Before\nVisible text\n" {
				t.Fatalf("extracted %q, want text both before and after the image", got)
			}
		})
	}
}
