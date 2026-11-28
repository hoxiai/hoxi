package attachment

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/hoxiai/hoxi/internal/subproc"
)

const macWritePDFJXA = `
ObjC.import("Foundation");
ObjC.import("AppKit");
ObjC.import("CoreGraphics");
const args = $.NSProcessInfo.processInfo.arguments;
if (args.count >= 7) {
  const inTxtPath = ObjC.unwrap(args.objectAtIndex(5));
  const outPdfPath = ObjC.unwrap(args.objectAtIndex(6));
  const rawStr = $.NSString.stringWithContentsOfFileEncodingError(inTxtPath, $.NSUTF8StringEncoding, null);
  const text = rawStr ? ObjC.unwrap(rawStr) : "";
  const tv = $.NSTextView.alloc.initWithFrame($.NSMakeRect(0, 0, 515, 760));
  tv.setString($(text));
  tv.setFont($.NSFont.systemFontOfSize(11.5));
  const pdfData = tv.dataWithPDFInsideRect(tv.bounds);
  if (pdfData) {
    pdfData.writeToFileAtomically(outPdfPath, true);
  }
}
`

func hasNonASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return true
		}
	}
	return false
}

func isValidPDFBytes(data []byte) bool {
	return len(data) > 64 && bytes.HasPrefix(data, []byte("%PDF-"))
}

func renderMacPDFBytes(text string) ([]byte, error) {
	inFile, err := os.CreateTemp("", "hoxi-pdf-txt-*.txt")
	if err != nil {
		return nil, err
	}
	inPath := inFile.Name()
	defer os.Remove(inPath)
	if _, err := inFile.WriteString(text); err != nil {
		_ = inFile.Close()
		return nil, err
	}
	_ = inFile.Close()

	outFile, err := os.CreateTemp("", "hoxi-pdf-out-*.pdf")
	if err != nil {
		return nil, err
	}
	outPath := outFile.Name()
	_ = outFile.Close()
	defer os.Remove(outPath)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := subproc.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", macWritePDFJXA, inPath, outPath)
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return os.ReadFile(outPath)
}

func buildPDFPrintHTML(text string) string {
	return `<!doctype html><html><head><meta charset="utf-8">` +
		`<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'">` +
		`<style>@page{size:A4;margin:18mm}body{margin:0;font-family:"Microsoft YaHei UI","Microsoft YaHei","PingFang SC","Noto Sans CJK SC","Segoe UI",sans-serif;font-size:11pt;line-height:1.55;color:#111;white-space:pre-wrap;word-break:break-word}</style>` +
		`</head><body>` + html.EscapeString(text) + `</body></html>`
}

func findPDFBrowserBin() string {
	var roots []string
	for _, key := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			roots = append(roots, v)
		}
	}
	return findPDFBrowserBinIn(roots, exec.LookPath)
}

func findPDFBrowserBinIn(roots []string, lookPath func(string) (string, error)) string {
	relPaths := [][]string{
		{"Microsoft", "Edge", "Application", "msedge.exe"},
		{"Google", "Chrome", "Application", "chrome.exe"},
	}
	for _, rel := range relPaths {
		for _, root := range roots {
			p := filepath.Join(append([]string{root}, rel...)...)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
	}
	if lookPath != nil {
		for _, name := range []string{"msedge", "chrome"} {
			if p, err := lookPath(name); err == nil && p != "" {
				return p
			}
		}
	}
	return ""
}

// renderBrowserPDFBytes prints offline HTML to PDF using a locally installed
// Edge or Chrome binary on Windows, embedding native CJK/Unicode TrueType fonts
// with zero network access.
func renderBrowserPDFBytes(text string) ([]byte, error) {
	bin := findPDFBrowserBin()
	if bin == "" {
		return nil, os.ErrNotExist
	}
	tmpDir, err := os.MkdirTemp("", "hoxi-pdf-render-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	inPath := filepath.Join(tmpDir, "input.html")
	outPath := filepath.Join(tmpDir, "output.pdf")
	profileDir := filepath.Join(tmpDir, "profile")
	if err := os.WriteFile(inPath, []byte(buildPDFPrintHTML(text)), 0o600); err != nil {
		return nil, err
	}
	fileURL := (&url.URL{
		Scheme: "file",
		Path:   "/" + strings.TrimPrefix(filepath.ToSlash(inPath), "/"),
	}).String()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := subproc.CommandContext(ctx, bin,
		"--headless",
		"--disable-gpu",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-sync",
		"--metrics-recording-only",
		"--no-pdf-header-footer",
		"--user-data-dir="+profileDir,
		"--print-to-pdf="+outPath,
		fileURL,
	)
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return os.ReadFile(outPath)
}

var winAnsiExtraToByte = map[rune]byte{
	'\u20AC': 0x80, '\u201A': 0x82, '\u0192': 0x83, '\u201E': 0x84,
	'\u2026': 0x85, '\u2020': 0x86, '\u2021': 0x87, '\u02C6': 0x88,
	'\u2030': 0x89, '\u0160': 0x8A, '\u2039': 0x8B, '\u0152': 0x8C,
	'\u017D': 0x8E, '\u2018': 0x91, '\u2019': 0x92, '\u201C': 0x93,
	'\u201D': 0x94, '\u2022': 0x95, '\u2013': 0x96, '\u2014': 0x97,
	'\u02DC': 0x98, '\u2122': 0x99, '\u0161': 0x9A, '\u203A': 0x9B,
	'\u0153': 0x9C, '\u017E': 0x9E, '\u0178': 0x9F,
}

func runeToWinAnsi(r rune) (byte, bool) {
	if r >= 0x20 && r <= 0x7E {
		return byte(r), true
	}
	if r >= 0xA0 && r <= 0xFF {
		return byte(r), true
	}
	b, ok := winAnsiExtraToByte[r]
	return b, ok
}

type pdfFontSlot uint8

const (
	pdfFontWinAnsi pdfFontSlot = iota // /F1 Helvetica WinAnsiEncoding
	pdfFontCJKGB                      // /F2 STSong-Light UniGB-UTF16-H (Chinese + CJK punctuation + Kana)
	pdfFontKorean                     // /F3 HYGoThic-Medium UniKS-UTF16-H (Korean Hangul)
	pdfFontUnicode                    // /F4 Identity-H + ToUnicode CMap (remaining Unicode)
)

func (f pdfFontSlot) resourceName() string {
	switch f {
	case pdfFontCJKGB:
		return "/F2"
	case pdfFontKorean:
		return "/F3"
	case pdfFontUnicode:
		return "/F4"
	default:
		return "/F1"
	}
}

func classifyPDFRune(r rune) (pdfFontSlot, byte) {
	if b, ok := runeToWinAnsi(r); ok {
		return pdfFontWinAnsi, b
	}
	if (r >= 0xAC00 && r <= 0xD7AF) || (r >= 0x1100 && r <= 0x11FF) || (r >= 0x3130 && r <= 0x318F) {
		return pdfFontKorean, 0
	}
	if (r >= 0x3000 && r <= 0x312F) ||
		(r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0x4E00 && r <= 0x9FFF) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFF00 && r <= 0xFFEF) {
		return pdfFontCJKGB, 0
	}
	return pdfFontUnicode, 0
}

func pdfRuneWidth(r rune) int {
	if _, ok := runeToWinAnsi(r); ok {
		return 1
	}
	return 2
}

func wrapPDFLines(text string, maxUnits int) []string {
	normalized := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	normalized = strings.ReplaceAll(normalized, "\t", "    ")
	rawLines := strings.Split(normalized, "\n")
	var wrapped []string
	for _, line := range rawLines {
		if line == "" {
			wrapped = append(wrapped, "")
			continue
		}
		var cur strings.Builder
		width := 0
		for _, r := range line {
			if r < 0x20 || r == 0x7F {
				continue
			}
			w := pdfRuneWidth(r)
			if width+w > maxUnits && cur.Len() > 0 {
				wrapped = append(wrapped, cur.String())
				cur.Reset()
				width = 0
			}
			cur.WriteRune(r)
			width += w
		}
		wrapped = append(wrapped, cur.String())
	}
	if len(wrapped) == 0 {
		wrapped = []string{""}
	}
	return wrapped
}

func escapeWinAnsiByte(b *strings.Builder, ch byte) {
	switch ch {
	case '\\':
		b.WriteString(`\\`)
	case '(':
		b.WriteString(`\(`)
	case ')':
		b.WriteString(`\)`)
	default:
		if ch >= 0x20 && ch <= 0x7E {
			b.WriteByte(ch)
		} else {
			fmt.Fprintf(b, "\\%03o", ch)
		}
	}
}

func encodeUTF16BEHex(r rune) string {
	if r <= 0xFFFF {
		return fmt.Sprintf("%04X", uint16(r))
	}
	r1, r2 := utf16.EncodeRune(r)
	return fmt.Sprintf("%04X%04X", uint16(r1), uint16(r2))
}

func buildToUnicodeCMap(used map[rune]struct{}) string {
	runes := make([]rune, 0, len(used))
	for r := range used {
		runes = append(runes, r)
	}
	sort.Slice(runes, func(i, j int) bool { return runes[i] < runes[j] })

	var cmap strings.Builder
	cmap.WriteString("/CIDInit /ProcSet findresource begin\n")
	cmap.WriteString("12 dict begin\n")
	cmap.WriteString("begincmap\n")
	cmap.WriteString("/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def\n")
	cmap.WriteString("/CMapName /Adobe-Identity-UCS def\n")
	cmap.WriteString("/CMapType 2 def\n")
	cmap.WriteString("3 begincodespacerange\n")
	cmap.WriteString("<0000> <D7FF>\n")
	cmap.WriteString("<E000> <FFFF>\n")
	cmap.WriteString("<D800DC00> <DBFFDFFF>\n")
	cmap.WriteString("endcodespacerange\n")

	const maxChunk = 100
	for i := 0; i < len(runes); i += maxChunk {
		end := i + maxChunk
		if end > len(runes) {
			end = len(runes)
		}
		chunk := runes[i:end]
		fmt.Fprintf(&cmap, "%d beginbfchar\n", len(chunk))
		for _, r := range chunk {
			hx := encodeUTF16BEHex(r)
			fmt.Fprintf(&cmap, "<%s> <%s>\n", hx, hx)
		}
		cmap.WriteString("endbfchar\n")
	}
	cmap.WriteString("endcmap\n")
	cmap.WriteString("CMapName currentdict /CMap defineresource pop\n")
	cmap.WriteString("end\n")
	cmap.WriteString("end\n")
	return cmap.String()
}

type pdfTextRun struct {
	font    pdfFontSlot
	winAnsi []byte
	runes   []rune
}

func splitPDFRuns(line string, usedFonts map[pdfFontSlot]bool, usedIdentity map[rune]struct{}) []pdfTextRun {
	var runs []pdfTextRun
	for _, r := range line {
		if r < 0x20 || r == 0x7F {
			continue
		}
		slot, winByte := classifyPDFRune(r)
		usedFonts[slot] = true
		if len(runs) == 0 || runs[len(runs)-1].font != slot {
			runs = append(runs, pdfTextRun{font: slot})
		}
		if slot == pdfFontWinAnsi {
			runs[len(runs)-1].winAnsi = append(runs[len(runs)-1].winAnsi, winByte)
		} else {
			runs[len(runs)-1].runes = append(runs[len(runs)-1].runes, r)
			if slot == pdfFontUnicode {
				usedIdentity[r] = struct{}{}
			}
		}
	}
	return runs
}

// buildPureGoPDF emits a standards-compliant PDF 1.4 document with zero external
// dependencies. ASCII/WinAnsi uses Type1 Helvetica (/F1); CJK uses standard
// predefined UTF-16BE Type0 CIDFonts (/F2 UniGB-UTF16-H, /F3 UniKS-UTF16-H);
// remaining Unicode runes use an Identity-H Type0 font (/F4) with a /ToUnicode
// CMap so characters are never replaced with '?'.
func buildPureGoPDF(text string) []byte {
	wrapped := wrapPDFLines(text, 85)

	const linesPerPage = 48
	var pages [][]string
	for i := 0; i < len(wrapped); i += linesPerPage {
		end := i + linesPerPage
		if end > len(wrapped) {
			end = len(wrapped)
		}
		pages = append(pages, wrapped[i:end])
	}

	usedFonts := map[pdfFontSlot]bool{pdfFontWinAnsi: true}
	usedIdentity := make(map[rune]struct{})
	pageStreams := make([]string, len(pages))
	for i, pageLines := range pages {
		var stream strings.Builder
		stream.WriteString("BT\n/F1 11 Tf\n50 780 Td\n")
		activeFont := pdfFontWinAnsi
		for lIdx, line := range pageLines {
			if lIdx > 0 {
				stream.WriteString("0 -15 Td\n")
			}
			runs := splitPDFRuns(line, usedFonts, usedIdentity)
			for _, run := range runs {
				if run.font != activeFont {
					fmt.Fprintf(&stream, "%s 11 Tf\n", run.font.resourceName())
					activeFont = run.font
				}
				if run.font == pdfFontWinAnsi {
					var lit strings.Builder
					for _, ch := range run.winAnsi {
						escapeWinAnsiByte(&lit, ch)
					}
					fmt.Fprintf(&stream, "(%s) Tj\n", lit.String())
				} else {
					var hx strings.Builder
					for _, r := range run.runes {
						hx.WriteString(encodeUTF16BEHex(r))
					}
					fmt.Fprintf(&stream, "<%s> Tj\n", hx.String())
				}
			}
		}
		stream.WriteString("ET\n")
		pageStreams[i] = stream.String()
	}

	// Allocate object IDs sequentially.
	nextID := 4 // 1=Catalog, 2=Pages, 3=F1 Helvetica
	var gbType0ID, gbCIDID, gbDescID int
	if usedFonts[pdfFontCJKGB] {
		gbType0ID, gbCIDID, gbDescID = nextID, nextID+1, nextID+2
		nextID += 3
	}
	var ksType0ID, ksCIDID, ksDescID int
	if usedFonts[pdfFontKorean] {
		ksType0ID, ksCIDID, ksDescID = nextID, nextID+1, nextID+2
		nextID += 3
	}
	var idType0ID, idCIDID, idDescID, idCMapID int
	if usedFonts[pdfFontUnicode] {
		idType0ID, idCIDID, idDescID, idCMapID = nextID, nextID+1, nextID+2, nextID+3
		nextID += 4
	}
	firstPageObjID := nextID
	totalObjects := (firstPageObjID - 1) + len(pages)*2
	offsets := make([]int, totalObjects+1)

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	writeObj := func(id int, body string) {
		offsets[id] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", id, body)
	}

	writeObj(1, "<< /Type /Catalog /Pages 2 0 R >>")
	var kids strings.Builder
	for i := range pages {
		fmt.Fprintf(&kids, "%d 0 R ", firstPageObjID+i*2)
	}
	writeObj(2, fmt.Sprintf("<< /Type /Pages /Kids [ %s] /Count %d >>", kids.String(), len(pages)))
	writeObj(3, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")

	var fontRes strings.Builder
	fontRes.WriteString("<< /F1 3 0 R")
	if gbType0ID > 0 {
		fmt.Fprintf(&fontRes, " /F2 %d 0 R", gbType0ID)
		writeObj(gbType0ID, fmt.Sprintf("<< /Type /Font /Subtype /Type0 /BaseFont /STSong-Light /Encoding /UniGB-UTF16-H /DescendantFonts [ %d 0 R ] >>", gbCIDID))
		writeObj(gbCIDID, fmt.Sprintf("<< /Type /Font /Subtype /CIDFontType0 /BaseFont /STSong-Light /CIDSystemInfo << /Registry (Adobe) /Ordering (GB1) /Supplement 4 >> /FontDescriptor %d 0 R /DW 1000 >>", gbDescID))
		writeObj(gbDescID, "<< /Type /FontDescriptor /FontName /STSong-Light /Flags 4 /FontBBox [-250 -250 1000 1000] /ItalicAngle 0 /Ascent 880 /Descent -120 /CapHeight 750 /StemV 80 >>")
	}
	if ksType0ID > 0 {
		fmt.Fprintf(&fontRes, " /F3 %d 0 R", ksType0ID)
		writeObj(ksType0ID, fmt.Sprintf("<< /Type /Font /Subtype /Type0 /BaseFont /HYGoThic-Medium /Encoding /UniKS-UTF16-H /DescendantFonts [ %d 0 R ] >>", ksCIDID))
		writeObj(ksCIDID, fmt.Sprintf("<< /Type /Font /Subtype /CIDFontType0 /BaseFont /HYGoThic-Medium /CIDSystemInfo << /Registry (Adobe) /Ordering (Korea1) /Supplement 2 >> /FontDescriptor %d 0 R /DW 1000 >>", ksDescID))
		writeObj(ksDescID, "<< /Type /FontDescriptor /FontName /HYGoThic-Medium /Flags 4 /FontBBox [-250 -250 1000 1000] /ItalicAngle 0 /Ascent 880 /Descent -120 /CapHeight 750 /StemV 80 >>")
	}
	if idType0ID > 0 {
		fmt.Fprintf(&fontRes, " /F4 %d 0 R", idType0ID)
		writeObj(idType0ID, fmt.Sprintf("<< /Type /Font /Subtype /Type0 /BaseFont /STSong-Light /Encoding /Identity-H /DescendantFonts [ %d 0 R ] /ToUnicode %d 0 R >>", idCIDID, idCMapID))
		writeObj(idCIDID, fmt.Sprintf("<< /Type /Font /Subtype /CIDFontType0 /BaseFont /STSong-Light /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> /FontDescriptor %d 0 R /DW 1000 >>", idDescID))
		writeObj(idDescID, "<< /Type /FontDescriptor /FontName /STSong-Light /Flags 4 /FontBBox [-250 -250 1000 1000] /ItalicAngle 0 /Ascent 880 /Descent -120 /CapHeight 750 /StemV 80 >>")
		cmap := buildToUnicodeCMap(usedIdentity)
		writeObj(idCMapID, fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(cmap), cmap))
	}
	fontRes.WriteString(" >>")

	for i, sBytes := range pageStreams {
		pageObjID := firstPageObjID + i*2
		contentObjID := pageObjID + 1
		writeObj(pageObjID, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font %s >> /Contents %d 0 R >>", fontRes.String(), contentObjID))
		writeObj(contentObjID, fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(sBytes), sBytes))
	}

	xrefPos := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", totalObjects+1)
	for id := 1; id <= totalObjects; id++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[id])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", totalObjects+1, xrefPos)
	return buf.Bytes()
}
