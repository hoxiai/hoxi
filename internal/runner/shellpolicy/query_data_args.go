package shellpolicy

import (
	"regexp"
	"strings"
)

// Literal data-argument masking for jq filter expressions and strictly
// read-only sqlite3 SQL queries. File paths, environment lookups (`env`/`$ENV`),
// module imports, sqlite3 dot-commands, writes, ATTACH and fileio functions are
// never masked so secret/destructive checks remain fail-closed.
// Mirrors web/src/policy/query-data-args.js.

const jqShortSwitches = "crsneaSMCRj0b"

var (
	jqLongSwitches = setOf(
		"--compact-output", "--raw-output", "--raw-output0", "--slurp",
		"--null-input", "--exit-status", "--ascii-output", "--sort-keys",
		"--monochrome-output", "--color-output", "--raw-input", "--join-output",
		"--unbuffered", "--seq", "--stream", "--stream-errors", "--tab",
		"--raw-string",
	)
	jqOneValueFlags  = setOf("--indent")
	jqTwoValueFlags  = setOf("--arg", "--argjson", "--slurpfile", "--rawfile", "--argfile")
	jqUnsafeFilterRe = regexp.MustCompile(`(?i)(?:^|[^.\w$])env\b|\$env\b|\b(?:import|include)\b`)

	sqliteSafeSwitches = setOf(
		"-readonly", "-header", "-noheader", "-column", "-csv", "-json",
		"-line", "-list", "-markdown", "-table", "-box", "-tabs", "-html",
		"-ascii", "-quote", "-batch", "-bail", "-safe",
	)
	sqliteOneValueFlags = setOf("-separator", "-nullvalue", "-newline")

	sqliteReadOnlyPrefixRe = regexp.MustCompile(`(?i)^(?:select\b|with\b|explain\s+(?:query\s+plan\s+)?select\b|pragma\s+(?:table_info|table_xinfo|index_list|index_info|index_xinfo|foreign_key_list|table_list|database_list)\b)`)
	sqliteUnsafeSQLRe      = regexp.MustCompile(`(?i)\b(?:delete|drop|insert|update|alter|vacuum|attach|detach|upsert|create|replace|reindex|pragma\s+\w+\s*=|load_extension|readfile|writefile|edit|fsdir|zipfile|fts3_tokenizer)\b`)
	standaloneRedirOpRe    = regexp.MustCompile(`^(?:\d*|&)(?:>>?|<<?|<&|>&|<>)$`)
)

// skipRedirToken reports whether seg[i] is an unquoted shell redirection token
// and returns the index of the last token belonging to that redirection so it
// is neither mistaken for a positional operand nor allowed to hide later flags.
func skipRedirToken(seg []dataToken, i int) (int, bool) {
	w := seg[i].value
	if !strings.ContainsAny(w, "<>") || seg[i].literal {
		return i, false
	}
	if standaloneRedirOpRe.MatchString(w) && i+1 < len(seg) {
		return i + 1, true
	}
	return i, true
}

// jqDataArguments masks only the single literal positional jq filter expression
// when every option across the segment has known arity (including options that
// follow the first positional, since jq parses flags anywhere before `--`), and
// the filter neither reads the environment (`env`/`$ENV`) nor loads modules
// (`import`/`include`). File operands, redirections, and `--rawfile`/`--slurpfile`/
// `--argfile` paths stay unmasked.
func jqDataArguments(seg []dataToken) []dataReplacement {
	filterIdx := -1
	afterDoubleDash := false
	for i := 1; i < len(seg); i++ {
		if nextI, ok := skipRedirToken(seg, i); ok {
			i = nextI
			continue
		}
		w := seg[i].value
		if !afterDoubleDash && w == "--" && seg[i].literal {
			afterDoubleDash = true
			continue
		}
		if !afterDoubleDash && strings.HasPrefix(w, "-") && w != "-" {
			if !seg[i].literal {
				return nil
			}
			if w == "-f" || w == "--from-file" || strings.HasPrefix(w, "--from-file=") ||
				w == "-L" || w == "--library-path" || strings.HasPrefix(w, "--library-path=") {
				return nil
			}
			if jqLongSwitches[w] {
				continue
			}
			flag, _, attached := strings.Cut(w, "=")
			if jqOneValueFlags[flag] {
				if !attached {
					i++
					if i >= len(seg) || !seg[i].literal {
						return nil
					}
				}
				continue
			}
			if jqTwoValueFlags[w] {
				if i+2 >= len(seg) {
					return nil
				}
				i += 2
				continue
			}
			if !strings.HasPrefix(w, "--") && len(w) > 1 {
				allKnown := true
				for j := 1; j < len(w); j++ {
					if strings.IndexByte(jqShortSwitches, w[j]) < 0 {
						allKnown = false
						break
					}
				}
				if allKnown {
					continue
				}
			}
			return nil
		}
		if filterIdx < 0 {
			filterIdx = i
		}
	}
	if filterIdx < 0 || !seg[filterIdx].literal || jqUnsafeFilterRe.MatchString(seg[filterIdx].value) {
		return nil
	}
	var out []dataReplacement
	return appendWholeWordMask(out, seg, filterIdx)
}

// sqliteReadOnlyQueryArguments masks only the single literal read-only SQL
// argument of `sqlite3 [safe-flags] <db> "<SELECT/PRAGMA>"`. The database path
// and redirections are never masked, and dot-commands, multi-statement SQL,
// comments, CR characters, writes, ATTACH, and fileio functions fail closed.
func sqliteReadOnlyQueryArguments(seg []dataToken) []dataReplacement {
	var pos []int
	afterDoubleDash := false
	for i := 1; i < len(seg); i++ {
		if nextI, ok := skipRedirToken(seg, i); ok {
			i = nextI
			continue
		}
		w := seg[i].value
		if !afterDoubleDash && w == "--" && seg[i].literal {
			afterDoubleDash = true
			continue
		}
		if !afterDoubleDash && strings.HasPrefix(w, "-") && w != "-" {
			if !seg[i].literal {
				return nil
			}
			if sqliteSafeSwitches[w] {
				continue
			}
			flag, _, attached := strings.Cut(w, "=")
			if sqliteOneValueFlags[flag] {
				if !attached {
					i++
					if i >= len(seg) || !seg[i].literal {
						return nil
					}
				}
				continue
			}
			return nil
		}
		pos = append(pos, i)
	}
	if len(pos) != 2 {
		return nil
	}
	sqlIdx := pos[1]
	if !seg[sqlIdx].literal || !isSafeReadOnlySQLiteArg(seg[sqlIdx].value) {
		return nil
	}
	var out []dataReplacement
	return appendWholeWordMask(out, seg, sqlIdx)
}

func isSafeReadOnlySQLiteArg(raw string) bool {
	if strings.Contains(raw, "\r") {
		return false
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.Contains(trimmed, "--") || strings.Contains(trimmed, "/*") {
		return false
	}
	for _, line := range strings.Split(trimmed, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), ".") {
			return false
		}
	}
	body := strings.TrimSpace(strings.TrimSuffix(trimmed, ";"))
	if body == "" || strings.Contains(body, ";") {
		return false
	}
	return sqliteReadOnlyPrefixRe.MatchString(body) && !sqliteUnsafeSQLRe.MatchString(body)
}
