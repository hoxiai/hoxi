package attachment

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractPDFTextPureGoDoesNotTruncateOnETInLiteralStrings(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pdfBytes := []byte(`%PDF-1.4
1 0 obj
<< >>
stream
BT
(GET /api/v1/SECRET?mode=RESET) Tj
(SET NET_TIMEOUT=30 RETURN DETAIL) Tj
(Nested (BT ET) and escaped \) markers) Tj
(FINAL LINE MUST SURVIVE AFTER ET WORDS) Tj
ET
endstream
endobj
%%EOF
`)
	pdfPath := filepath.Join(dir, "ascii_et_words.pdf")
	if err := os.WriteFile(pdfPath, pdfBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	extracted := ExtractPDFTextPureGo(pdfPath)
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
