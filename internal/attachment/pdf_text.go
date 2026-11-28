package attachment

import (
	"bytes"
	"compress/zlib"
	"encoding/hex"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type pdfTextContext struct {
	toUnicode map[string]string
	utf16Hex  bool
	winAnsi   bool
}

// extractPDFTextPureGo extracts text literals and Unicode hex strings from
// uncompressed and FlateDecode PDF content streams without requiring external tools.
func extractPDFTextPureGo(pdfPath string) string {
	raw, err := os.ReadFile(pdfPath)
	if err != nil || len(raw) == 0 {
		return ""
	}
	streams := collectPDFStreams(raw)
	ctx := pdfTextContext{
		toUnicode: make(map[string]string),
		utf16Hex: bytes.Contains(raw, []byte("/UniGB-UTF16-H")) ||
			bytes.Contains(raw, []byte("/UniCNS-UTF16-H")) ||
			bytes.Contains(raw, []byte("/UniJIS-UTF16-H")) ||
			bytes.Contains(raw, []byte("/UniKS-UTF16-H")) ||
			bytes.Contains(raw, []byte("/Identity-H")),
		winAnsi: bytes.Contains(raw, []byte("/WinAnsiEncoding")),
	}
	for _, content := range streams {
		if bytes.Contains(content, []byte("begincmap")) {
			parseToUnicodeCMap(content, ctx.toUnicode)
		}
	}
	var out strings.Builder
	for _, content := range streams {
		if !bytes.Contains(content, []byte("BT")) {
			continue
		}
		extractPDFTextObjects(content, &ctx, &out)
		if out.Len() >= 128*1024 {
			break
		}
	}
	return strings.TrimSpace(out.String())
}

func collectPDFStreams(raw []byte) [][]byte {
	var streams [][]byte
	search := raw
	for len(search) > 0 {
		idx := bytes.Index(search, []byte("stream"))
		if idx < 0 {
			break
		}
		headerStart := idx - 256
		if headerStart < 0 {
			headerStart = 0
		}
		dictSlice := search[headerStart:idx]
		afterStream := search[idx+len("stream"):]
		if len(afterStream) > 0 && afterStream[0] == '\r' {
			afterStream = afterStream[1:]
		}
		if len(afterStream) == 0 || afterStream[0] != '\n' {
			search = search[idx+len("stream"):]
			continue
		}
		afterStream = afterStream[1:]
		endIdx := bytes.Index(afterStream, []byte("endstream"))
		if endIdx < 0 {
			break
		}
		streamData := bytes.TrimRight(afterStream[:endIdx], "\r\n")
		search = afterStream[endIdx+len("endstream"):]

		content := streamData
		if bytes.Contains(dictSlice, []byte("/FlateDecode")) {
			zr, err := zlib.NewReader(bytes.NewReader(streamData))
			if err != nil {
				continue
			}
			decomp, err := io.ReadAll(io.LimitReader(zr, 8*1024*1024))
			_ = zr.Close()
			if err != nil || len(decomp) == 0 {
				continue
			}
			content = decomp
		}
		streams = append(streams, content)
	}
	return streams
}

func parseToUnicodeCMap(content []byte, dst map[string]string) {
	lines := strings.Split(string(content), "\n")
	mode := ""
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		switch {
		case strings.HasSuffix(line, "beginbfchar"):
			mode = "bfchar"
			continue
		case line == "endbfchar":
			mode = ""
			continue
		case strings.HasSuffix(line, "beginbfrange"):
			mode = "bfrange"
			continue
		case line == "endbfrange":
			mode = ""
			continue
		}
		if mode == "bfchar" {
			toks := extractHexTokens(line)
			if len(toks) >= 2 {
				dst[toks[0]] = decodeUTF16BEHexString(toks[1])
			}
		} else if mode == "bfrange" {
			toks := extractHexTokens(line)
			if len(toks) == 3 && len(toks[0]) == len(toks[1]) && len(toks[0]) <= 8 {
				lo, err1 := strconv.ParseUint(toks[0], 16, 32)
				hi, err2 := strconv.ParseUint(toks[1], 16, 32)
				base, err3 := strconv.ParseUint(toks[2], 16, 32)
				if err1 == nil && err2 == nil && err3 == nil && hi >= lo && hi-lo <= 1024 {
					width := len(toks[0])
					dstWidth := len(toks[2])
					for c := lo; c <= hi; c++ {
						srcHex := formatUpperHex(c, width)
						dstHex := formatUpperHex(base+(c-lo), dstWidth)
						dst[srcHex] = decodeUTF16BEHexString(dstHex)
					}
				}
			}
		}
	}
}

func formatUpperHex(v uint64, width int) string {
	s := strings.ToUpper(strconv.FormatUint(v, 16))
	if len(s) < width {
		s = strings.Repeat("0", width-len(s)) + s
	}
	return s
}

func extractHexTokens(line string) []string {
	var toks []string
	for i := 0; i < len(line); i++ {
		if line[i] != '<' {
			continue
		}
		end := strings.IndexByte(line[i+1:], '>')
		if end < 0 {
			break
		}
		tok := strings.ToUpper(strings.TrimSpace(line[i+1 : i+1+end]))
		if tok != "" {
			toks = append(toks, tok)
		}
		i += end + 1
	}
	return toks
}

func decodeUTF16BEBytes(raw []byte) string {
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		raw = raw[2:]
	}
	u16 := make([]uint16, 0, len(raw)/2)
	for j := 0; j+1 < len(raw); j += 2 {
		u16 = append(u16, uint16(raw[j])<<8|uint16(raw[j+1]))
	}
	return string(utf16.Decode(u16))
}

func decodeUTF16BEHexString(hx string) string {
	if len(hx)%2 == 1 {
		hx += "0"
	}
	raw, err := hex.DecodeString(hx)
	if err != nil || len(raw) == 0 {
		return ""
	}
	return decodeUTF16BEBytes(raw)
}

func isPDFWhitespace(b byte) bool {
	return b == 0 || b == '\t' || b == '\n' || b == '\f' || b == '\r' || b == ' '
}

func isPDFDelimiter(b byte) bool {
	switch b {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	default:
		return false
	}
}

func skipPDFComment(buf []byte, i int) int {
	for i < len(buf) && buf[i] != '\n' && buf[i] != '\r' {
		i++
	}
	return i
}

func skipPDFLiteralString(buf []byte, start int) int {
	depth := 1
	i := start + 1
	for i < len(buf) && depth > 0 {
		switch buf[i] {
		case '\\':
			i += 2
			continue
		case '(':
			depth++
		case ')':
			depth--
		}
		i++
	}
	if i > len(buf) {
		return len(buf)
	}
	return i
}

func skipPDFHexString(buf []byte, start int) int {
	end := bytes.IndexByte(buf[start+1:], '>')
	if end < 0 {
		return len(buf)
	}
	return start + 1 + end + 1
}

func extractPDFTextObjects(content []byte, ctx *pdfTextContext, out *strings.Builder) {
	var line strings.Builder
	flushLine := func() {
		if s := strings.TrimSpace(line.String()); s != "" {
			out.WriteString(s)
			out.WriteByte('\n')
		}
		line.Reset()
	}

	inText := false
	dictDepth := 0
	for i := 0; i < len(content); {
		b := content[i]
		if isPDFWhitespace(b) {
			i++
			continue
		}
		switch b {
		case '%':
			i = skipPDFComment(content, i+1)
			continue
		case '(':
			if inText && dictDepth == 0 {
				lit, next := parsePDFLiteralString(content, i, ctx.winAnsi)
				i = next
				line.WriteString(lit)
			} else {
				i = skipPDFLiteralString(content, i)
			}
			continue
		case '<':
			if i+1 < len(content) && content[i+1] == '<' {
				dictDepth++
				i += 2
				continue
			}
			if inText && dictDepth == 0 {
				decoded, next := parsePDFHexString(content, i, ctx)
				i = next
				line.WriteString(decoded)
			} else {
				i = skipPDFHexString(content, i)
			}
			continue
		case '>':
			if i+1 < len(content) && content[i+1] == '>' {
				if dictDepth > 0 {
					dictDepth--
				}
				i += 2
				continue
			}
			i++
			continue
		case '/':
			i++
			for i < len(content) && !isPDFWhitespace(content[i]) && !isPDFDelimiter(content[i]) {
				i++
			}
			continue
		case '[', ']', '{', '}', ')':
			i++
			continue
		}

		start := i
		for i < len(content) && !isPDFWhitespace(content[i]) && !isPDFDelimiter(content[i]) {
			i++
		}
		if dictDepth > 0 {
			continue
		}
		tok := content[start:i]
		if !inText {
			switch string(tok) {
			case "BI":
				i = skipPDFInlineImage(content, i)
			case "BT":
				inText = true
			}
			continue
		}
		switch {
		case bytes.Equal(tok, []byte("ET")):
			flushLine()
			inText = false
		case bytes.Equal(tok, []byte("Td")), bytes.Equal(tok, []byte("TD")), bytes.Equal(tok, []byte("T*")):
			if line.Len() > 0 {
				flushLine()
			}
		}
	}
	if inText {
		flushLine()
	}
}

func parsePDFHexString(buf []byte, start int, ctx *pdfTextContext) (string, int) {
	if start >= len(buf) || buf[start] != '<' {
		return "", start + 1
	}
	end := bytes.IndexByte(buf[start+1:], '>')
	if end < 0 {
		return "", len(buf)
	}
	next := start + 1 + end + 1
	var clean strings.Builder
	for _, b := range buf[start+1 : start+1+end] {
		switch {
		case b >= '0' && b <= '9', b >= 'A' && b <= 'F':
			clean.WriteByte(b)
		case b >= 'a' && b <= 'f':
			clean.WriteByte(b - 'a' + 'A')
		}
	}
	hx := clean.String()
	if hx == "" {
		return "", next
	}
	if len(hx)%2 == 1 {
		hx += "0"
	}
	if len(ctx.toUnicode) > 0 {
		var b strings.Builder
		matched := false
		for pos := 0; pos < len(hx); {
			if pos+8 <= len(hx) {
				if val, ok := ctx.toUnicode[hx[pos:pos+8]]; ok {
					b.WriteString(val)
					matched = true
					pos += 8
					continue
				}
			}
			if pos+4 <= len(hx) {
				if val, ok := ctx.toUnicode[hx[pos:pos+4]]; ok {
					b.WriteString(val)
					matched = true
					pos += 4
					continue
				}
			}
			if val, ok := ctx.toUnicode[hx[pos:pos+2]]; ok {
				b.WriteString(val)
				matched = true
				pos += 2
				continue
			}
			if ctx.utf16Hex && pos+4 <= len(hx) {
				b.WriteString(decodeUTF16BEHexString(hx[pos : pos+4]))
				pos += 4
			} else {
				pos += 2
			}
		}
		if matched {
			return b.String(), next
		}
	}
	raw, err := hex.DecodeString(hx)
	if err != nil || len(raw) == 0 {
		return "", next
	}
	if ctx.utf16Hex || (len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF) {
		return decodeUTF16BEBytes(raw), next
	}
	if utf8.Valid(raw) {
		return string(raw), next
	}
	return decodeWinAnsiBytes(raw), next
}

var winAnsiByteToRune = [32]rune{
	'\u20AC', 0, '\u201A', '\u0192', '\u201E', '\u2026', '\u2020', '\u2021',
	'\u02C6', '\u2030', '\u0160', '\u2039', '\u0152', 0, '\u017D', 0,
	0, '\u2018', '\u2019', '\u201C', '\u201D', '\u2022', '\u2013', '\u2014',
	'\u02DC', '\u2122', '\u0161', '\u203A', '\u0153', 0, '\u017E', '\u0178',
}

func decodeWinAnsiBytes(raw []byte) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, ch := range raw {
		switch {
		case ch < 0x80:
			b.WriteByte(ch)
		case ch <= 0x9F:
			if r := winAnsiByteToRune[ch-0x80]; r != 0 {
				b.WriteRune(r)
			}
		default:
			b.WriteRune(rune(ch))
		}
	}
	return b.String()
}

func parsePDFLiteralString(buf []byte, start int, winAnsi bool) (string, int) {
	if start >= len(buf) || buf[start] != '(' {
		return "", start + 1
	}
	var raw []byte
	depth := 1
	i := start + 1
	for i < len(buf) && depth > 0 {
		ch := buf[i]
		if ch == '\\' {
			i++
			if i >= len(buf) {
				break
			}
			esc := buf[i]
			switch esc {
			case 'n':
				raw = append(raw, '\n')
			case 'r':
				raw = append(raw, '\r')
			case 't':
				raw = append(raw, '\t')
			case 'b':
				raw = append(raw, '\b')
			case 'f':
				raw = append(raw, '\f')
			case '(', ')', '\\':
				raw = append(raw, esc)
			default:
				if esc >= '0' && esc <= '7' {
					val := int(esc - '0')
					for k := 0; k < 2 && i+1 < len(buf) && buf[i+1] >= '0' && buf[i+1] <= '7'; k++ {
						i++
						val = val*8 + int(buf[i]-'0')
					}
					raw = append(raw, byte(val))
				} else {
					raw = append(raw, esc)
				}
			}
			i++
			continue
		}
		if ch == '(' {
			depth++
			raw = append(raw, ch)
		} else if ch == ')' {
			depth--
			if depth > 0 {
				raw = append(raw, ch)
			}
		} else {
			raw = append(raw, ch)
		}
		i++
	}
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		return decodeUTF16BEBytes(raw), i
	}
	hasHighByte := false
	for _, b := range raw {
		if b >= 0x80 {
			hasHighByte = true
			break
		}
	}
	if hasHighByte && (winAnsi || !utf8.Valid(raw)) {
		return decodeWinAnsiBytes(raw), i
	}
	return string(raw), i
}
