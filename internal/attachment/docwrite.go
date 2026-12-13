package attachment

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

func writeBytesAtomically(targetPath string, data []byte) error {
	return hoxipaths.WriteFileAtomic(targetPath, data, 0o644)
}

func xmlEscapeString(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func sanitizeSheetTitle(name string, idx int) string {
	cleaned := strings.TrimSpace(name)
	for _, ch := range []string{"\\", "/", "?", "*", ":", "[", "]"} {
		cleaned = strings.ReplaceAll(cleaned, ch, "_")
	}
	if cleaned == "" {
		return fmt.Sprintf("Sheet%d", idx)
	}
	runes := []rune(cleaned)
	if len(runes) > 31 {
		cleaned = string(runes[:31])
	}
	return cleaned
}

func isStrictNumber(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	if len(trimmed) > 1 && trimmed[0] == '0' && trimmed[1] != '.' {
		// Preserve leading-zero identifiers (like zip codes / SKUs "00123") as text.
		return false
	}
	if len(trimmed) > 15 {
		// Preserve long numeric IDs (like order numbers / bank card numbers) as text.
		return false
	}
	_, err := strconv.ParseFloat(trimmed, 64)
	return err == nil
}

// WriteXLSXFile creates an .xlsx workbook from one or more sheets using pure Go.
func WriteXLSXFile(targetPath string, sheets []SpreadsheetSheet) error {
	if len(sheets) == 0 {
		sheets = []SpreadsheetSheet{{Name: "Sheet1", Rows: [][]string{}}}
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	addZipFile := func(name, body string) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(body))
		return err
	}

	var sharedStrings []string
	sharedIndex := make(map[string]int)
	internString := func(s string) int {
		if idx, ok := sharedIndex[s]; ok {
			return idx
		}
		idx := len(sharedStrings)
		sharedStrings = append(sharedStrings, s)
		sharedIndex[s] = idx
		return idx
	}

	var ctOverrides strings.Builder
	var wbSheets strings.Builder
	var wbRels strings.Builder

	for i, sheet := range sheets {
		sheetNum := i + 1
		sheetName := sanitizeSheetTitle(sheet.Name, sheetNum)
		fmt.Fprintf(&ctOverrides, `<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, sheetNum)
		fmt.Fprintf(&wbSheets, `<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, xmlEscapeString(sheetName), sheetNum, sheetNum)
		fmt.Fprintf(&wbRels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, sheetNum, sheetNum)

		var ws strings.Builder
		ws.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
		ws.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
		for rIdx, row := range sheet.Rows {
			rowNum := rIdx + 1
			fmt.Fprintf(&ws, `<row r="%d">`, rowNum)
			for cIdx, rawVal := range row {
				val := strings.TrimSpace(rawVal)
				if val == "" {
					continue
				}
				cellRef := fmt.Sprintf("%s%d", ExcelColName(cIdx), rowNum)
				styleAttr := ""
				if rIdx == 0 {
					styleAttr = ` s="1"`
				}
				if strings.HasPrefix(val, "=") && len(val) > 1 {
					fmt.Fprintf(&ws, `<c r="%s"%s><f>%s</f></c>`, cellRef, styleAttr, xmlEscapeString(val[1:]))
				} else if isStrictNumber(val) {
					fmt.Fprintf(&ws, `<c r="%s"%s><v>%s</v></c>`, cellRef, styleAttr, xmlEscapeString(val))
				} else if strings.EqualFold(val, "TRUE") || strings.EqualFold(val, "FALSE") {
					bVal := "0"
					if strings.EqualFold(val, "TRUE") {
						bVal = "1"
					}
					fmt.Fprintf(&ws, `<c r="%s"%s t="b"><v>%s</v></c>`, cellRef, styleAttr, bVal)
				} else {
					sIdx := internString(rawVal)
					fmt.Fprintf(&ws, `<c r="%s"%s t="s"><v>%d</v></c>`, cellRef, styleAttr, sIdx)
				}
			}
			ws.WriteString(`</row>`)
		}
		ws.WriteString(`</sheetData></worksheet>`)
		if err := addZipFile(fmt.Sprintf("xl/worksheets/sheet%d.xml", sheetNum), ws.String()); err != nil {
			return err
		}
	}

	stylesRelID := len(sheets) + 1
	sstRelID := len(sheets) + 2
	fmt.Fprintf(&wbRels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`, stylesRelID)
	fmt.Fprintf(&wbRels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>`, sstRelID)

	contentTypes := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
		`<Default Extension="xml" ContentType="application/xml"/>` +
		`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>` +
		`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>` +
		`<Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/>` +
		ctOverrides.String() + `</Types>`
	if err := addZipFile("[Content_Types].xml", contentTypes); err != nil {
		return err
	}

	rootRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
		`</Relationships>`
	if err := addZipFile("_rels/.rels", rootRels); err != nil {
		return err
	}

	workbookXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
		`<sheets>` + wbSheets.String() + `</sheets></workbook>`
	if err := addZipFile("xl/workbook.xml", workbookXML); err != nil {
		return err
	}

	workbookRelsXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		wbRels.String() + `</Relationships>`
	if err := addZipFile("xl/_rels/workbook.xml.rels", workbookRelsXML); err != nil {
		return err
	}

	stylesXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
		`<fonts count="2"><font><sz val="11"/><name val="Calibri"/></font><font><b/><sz val="11"/><name val="Calibri"/></font></fonts>` +
		`<fills count="2"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill></fills>` +
		`<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>` +
		`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
		`<cellXfs count="2"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/><xf numFmtId="0" fontId="1" fillId="0" borderId="0" xfId="0" applyFont="1"/></cellXfs>` +
		`</styleSheet>`
	if err := addZipFile("xl/styles.xml", stylesXML); err != nil {
		return err
	}

	var sstXML strings.Builder
	sstXML.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	fmt.Fprintf(&sstXML, `<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="%d" uniqueCount="%d">`, len(sharedStrings), len(sharedStrings))
	for _, s := range sharedStrings {
		fmt.Fprintf(&sstXML, `<si><t xml:space="preserve">%s</t></si>`, xmlEscapeString(s))
	}
	sstXML.WriteString(`</sst>`)
	if err := addZipFile("xl/sharedStrings.xml", sstXML.String()); err != nil {
		return err
	}

	if err := zw.Close(); err != nil {
		return err
	}
	return writeBytesAtomically(targetPath, buf.Bytes())
}

// WriteDelimitedFile writes rows to a .csv or .tsv file atomically.
func WriteDelimitedFile(targetPath string, rows [][]string, comma rune) error {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	if comma != 0 {
		w.Comma = comma
	}
	for _, row := range rows {
		if err := w.Write(row); err != nil {
			return err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}
	return writeBytesAtomically(targetPath, buf.Bytes())
}
