package attachment

import (
	"bytes"
	"strconv"
)

// Inline image samples are opaque to the content-stream lexer. For unfiltered
// images with known geometry, count bytes so even a sample containing " EI "
// cannot end the image early. For other encodings use a delimited EI marker.
func skipPDFInlineImage(buf []byte, i int) int {
	width, height, bits, components := 0, 0, 0, 0
	key := ""
	filtered, mask := false, false
	for i < len(buf) {
		start := i
		switch b := buf[i]; {
		case isPDFWhitespace(b):
			i++
			continue
		case b == '%':
			i = skipPDFComment(buf, i+1)
			continue
		case b == '(':
			i = skipPDFLiteralString(buf, i)
			key = ""
			continue
		case b == '<' && i+1 < len(buf) && buf[i+1] != '<':
			i = skipPDFHexString(buf, i)
			key = ""
			continue
		}
		i++
		if buf[start] == '/' || !isPDFDelimiter(buf[start]) {
			for i < len(buf) && !isPDFWhitespace(buf[i]) && !isPDFDelimiter(buf[i]) {
				i++
			}
		}
		tok := string(buf[start:i])
		if tok == "ID" && i < len(buf) && isPDFWhitespace(buf[i]) {
			if buf[i] == '\r' && i+1 < len(buf) && buf[i+1] == '\n' {
				i++
			}
			i++
			if mask {
				bits, components = 1, 1
			}
			if !filtered && width > 0 && height > 0 && bits > 0 && bits <= 16 && components > 0 {
				// Dimensions are parsed as 32-bit values; rowBytes fits in int64.
				rowBytes := (int64(width)*int64(bits)*int64(components) + 7) / 8
				if int64(height) <= int64(len(buf)-i)/rowBytes {
					end := i + int(rowBytes*int64(height))
					for end < len(buf) && isPDFWhitespace(buf[end]) {
						end++
					}
					if pdfInlineImageEnd(buf, end) {
						return end + 2
					}
				}
			}
			for j := i; j < len(buf); j++ {
				if isPDFWhitespace(buf[j-1]) && pdfInlineImageEnd(buf, j) {
					return j + 2
				}
			}
			return len(buf)
		}
		switch key {
		case "/W", "/Width":
			width = pdfImageInt(tok)
		case "/H", "/Height":
			height = pdfImageInt(tok)
		case "/BPC", "/BitsPerComponent":
			bits = pdfImageInt(tok)
		case "/CS", "/ColorSpace":
			switch tok {
			case "/G", "/DeviceGray":
				components = 1
			case "/RGB", "/DeviceRGB":
				components = 3
			case "/CMYK", "/DeviceCMYK":
				components = 4
			}
		case "/IM", "/ImageMask":
			mask = tok == "true"
		case "/F", "/Filter":
			filtered = true
		}
		if key == "" && buf[start] == '/' {
			key = tok
		} else {
			key = ""
		}
	}
	return len(buf)
}

func pdfImageInt(tok string) int {
	n, _ := strconv.ParseInt(tok, 10, 32)
	return int(n)
}

func pdfInlineImageEnd(buf []byte, i int) bool {
	return len(buf)-i >= 2 && bytes.Equal(buf[i:i+2], []byte("EI")) &&
		(i+2 == len(buf) || isPDFWhitespace(buf[i+2]) || isPDFDelimiter(buf[i+2]))
}
