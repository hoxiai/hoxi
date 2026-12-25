package shellpolicy

import (
	"path/filepath"
	"regexp"
	"strings"
)

// A short option in these sets never consumes the following word. The two
// tools differ (e.g. grep -r is recursive, rg -r takes a replacement).
const (
	rgSearchSwitches      = ".0abcFhHiIlLnNopPqsSuUvVwxz"
	grepSearchSwitches    = "abcEFGHiIhlLnoPqRrsvVwxZ"
	gitGrepSearchSwitches = "aIiwhvEFGPnlLzcoqpW"
)

var (
	rgValueFlags = setOf("-A", "-B", "-C", "-m", "-g", "-t", "-T", "-M", "-j", "-d", "-E", "-r",
		"--glob", "--iglob", "--type", "--type-not", "--type-add", "--type-clear", "--max-count",
		"--context", "--after-context", "--before-context", "--max-columns", "--threads",
		"--max-depth", "--maxdepth", "--sort", "--sortr", "--color", "--colors", "--encoding",
		"--replace", "--max-filesize", "--path-separator", "--context-separator", "--engine",
		"--pre", "--pre-glob", "--dfa-size-limit", "--regex-size-limit", "--field-match-separator")
	grepValueFlags = setOf("-A", "-B", "-C", "-m", "-d", "-D", "--include", "--exclude",
		"--exclude-dir", "--exclude-from", "--max-count", "--context", "--after-context",
		"--before-context", "--color", "--colour", "--label", "--binary-files", "--devices",
		"--directories", "--group-separator")
	gitGrepValueFlags = setOf("-A", "-B", "-C", "-m", "--max-count", "--max-depth", "--threads",
		"--after-context", "--before-context", "--context", "--parent-basename")
	gitGrepSwitches = setOf("--cached", "--untracked", "--no-index", "--no-exclude-standard",
		"--exclude-standard", "--recurse-submodules", "--text", "--textconv", "--no-textconv",
		"--ignore-case", "--word-regexp", "--invert-match", "--full-name", "--extended-regexp",
		"--basic-regexp", "--perl-regexp", "--fixed-strings", "--line-number", "--column",
		"--files-with-matches", "--name-only", "--files-without-match", "--null", "--count",
		"--all-match", "--quiet", "--heading", "--break", "--show-function", "--function-context",
		"--only-matching", "--and", "--or", "--not", "--no-color", "--color")
	cargoTestSwitches = setOf("--lib", "--bins", "--tests", "--benches", "--examples", "--all-targets",
		"--all-features", "--no-default-features", "--workspace", "--all", "--release", "--no-run",
		"--no-fail-fast", "--quiet", "-q", "--verbose", "-v", "--offline", "--frozen", "--locked", "--doc")
	cargoTestValueFlags = setOf("-p", "--package", "--bin", "--test", "--bench", "--example",
		"-F", "--features", "--target", "--profile", "-j", "--jobs", "--color", "--message-format")
	hoxiCodeIndexQuerySubs    = setOf("search", "callers", "callees", "impact", "context")
	xargsSearchAttachedFlagRe = regexp.MustCompile(`^-(?:[nLPs][1-9]\d*|-max-(?:args|lines|procs)=[1-9]\d*)$`)
)

var searchSwitches = setOf("--line-number", "--no-line-number", "--ignore-case", "--case-sensitive", "--smart-case",
	"--fixed-strings", "--word-regexp", "--line-regexp", "--invert-match", "--only-matching",
	"--with-filename", "--no-filename", "--hidden", "--no-ignore", "--no-heading",
	"--heading", "--count", "--count-matches", "--files-with-matches", "--files-without-match", "--multiline",
	"--multiline-dotall", "--no-messages", "--json", "--column", "--no-column", "--vimgrep",
	"--stats", "--pcre2", "--trim", "--byte-offset", "--passthru", "--text", "--search-zip")

var diffSearchSwitches = setOf("--cached", "--staged", "--stat", "--name-only", "--name-status", "--patch", "--pickaxe-all", "--pickaxe-regex")

func gitDiffSearchArguments(seg []dataToken, start int) []dataReplacement {
	var out []dataReplacement
	for i := start; i < len(seg); i++ {
		word := seg[i].value
		if !seg[i].literal {
			break
		}
		if diffSearchSwitches[word] {
			continue
		}
		if !strings.HasPrefix(word, "-G") && !strings.HasPrefix(word, "-S") {
			break
		}
		if len(word) == 2 {
			i++
		}
		out = appendWholeWordMask(out, seg, i)
	}
	return out
}

func appendFlagValueMask(out []dataReplacement, seg []dataToken, idx int, flag string, attached bool) []dataReplacement {
	if idx <= 0 || idx >= len(seg) || !seg[idx].literal || strings.ContainsAny(seg[idx-1].value, "<>") {
		return out
	}
	if attached {
		return append(out, dataReplacement{start: seg[idx].start, end: seg[idx].end, text: flag + "=" + maskedDataArgument})
	}
	return appendWholeWordMask(out, seg, idx)
}

// Identify a positional pattern only if all options have known arity.
// After -e or -f, positional operands always name files. Pure exclusion flags
// (`grep --exclude`, `grep --exclude-dir`, `rg -g '!...'`) are masked as data
// because they only skip paths and never read excluded files.
func searchDataArguments(seg []dataToken) []dataReplacement {
	grep := filepath.Base(seg[0].value) != "rg"
	valueFlags, shortSwitches := rgValueFlags, rgSearchSwitches
	if grep {
		valueFlags, shortSwitches = grepValueFlags, grepSearchSwitches
	}
	var out []dataReplacement
	explicit := false
	positional := -1
	for i := 1; i < len(seg); i++ {
		word := seg[i].value
		if word == "--" && seg[i].literal {
			if positional == -1 {
				positional = i + 1
			}
			break
		}
		if !strings.HasPrefix(word, "-") || word == "-" {
			if positional == -1 {
				positional = i
			}
			continue
		}
		if !seg[i].literal || (grep && positional >= 0) {
			return out
		}
		flag, valPart, attached := strings.Cut(word, "=")
		if !strings.HasPrefix(word, "--") {
			j := 1
			for j < len(word) && strings.IndexByte(shortSwitches, word[j]) >= 0 {
				j++
			}
			if j == len(word) {
				continue
			}
			flag, valPart, attached = "-"+word[j:j+1], word[j+1:], j+1 < len(word)
		}
		if searchSwitches[flag] {
			continue
		}
		// Some grep implementations have optional values for context and color.
		if grep && !attached && (flag == "-C" || flag == "--context" || flag == "--color" || flag == "--colour") {
			return out
		}
		pattern := flag == "-e" || flag == "--regexp"
		file := flag == "-f" || flag == "--file"
		if positional >= 0 && (pattern || file) {
			// A later -e/-f turns the earlier positional word into a file path.
			return out
		}
		if !pattern && !file && !valueFlags[flag] {
			return out
		}
		if !attached {
			i++
			if i == len(seg) || !seg[i].literal {
				return out
			}
			valPart = seg[i].value
		}
		if pattern || file {
			explicit = true
		}
		if pattern {
			out = appendWholeWordMask(out, seg, i)
		} else if grep && (flag == "--exclude" || flag == "--exclude-dir") {
			out = appendFlagValueMask(out, seg, i, flag, attached)
		} else if !grep && (flag == "-g" || flag == "--glob" || flag == "--iglob") && strings.HasPrefix(valPart, "!") {
			if attached {
				if strings.HasPrefix(flag, "--") {
					out = appendFlagValueMask(out, seg, i, flag, true)
				} else {
					out = append(out, dataReplacement{start: seg[i].start, end: seg[i].end, text: flag + " " + maskedDataArgument})
				}
			} else {
				out = appendWholeWordMask(out, seg, i)
			}
		}
	}
	if !explicit {
		out = appendWholeWordMask(out, seg, positional)
	}
	return out
}

// gitGrepDataArguments masks literal search patterns of `git grep` while
// leaving `-f` pattern files and trailing tree/path operands unmasked.
func gitGrepDataArguments(seg []dataToken, start int) []dataReplacement {
	var out []dataReplacement
	explicit := false
	positional := -1
	for i := start; i < len(seg); i++ {
		word := seg[i].value
		if word == "--" && seg[i].literal {
			if positional == -1 {
				positional = i + 1
			}
			break
		}
		if !strings.HasPrefix(word, "-") || word == "-" {
			if positional == -1 {
				positional = i
			}
			continue
		}
		if !seg[i].literal || positional >= 0 {
			return out
		}
		flag, _, attached := strings.Cut(word, "=")
		if !strings.HasPrefix(word, "--") {
			j := 1
			for j < len(word) && strings.IndexByte(gitGrepSearchSwitches, word[j]) >= 0 {
				j++
			}
			if j == len(word) {
				continue
			}
			flag, attached = "-"+word[j:j+1], j+1 < len(word)
		}
		if gitGrepSwitches[flag] {
			continue
		}
		pattern := flag == "-e" || flag == "--regexp"
		file := flag == "-f"
		if !pattern && !file && !gitGrepValueFlags[flag] {
			return out
		}
		if !attached {
			i++
			if i == len(seg) || !seg[i].literal {
				return out
			}
		}
		if pattern || file {
			explicit = true
		}
		if pattern {
			out = appendWholeWordMask(out, seg, i)
		}
	}
	if !explicit {
		out = appendWholeWordMask(out, seg, positional)
	}
	return out
}

// excludeFlagDataArguments masks pure exclusion patterns (`--exclude`,
// `--exclude-dir`) on tar and rsync. `--exclude-from` reads a file and is
// never masked.
func excludeFlagDataArguments(seg []dataToken) []dataReplacement {
	return flagValueReplacements(seg, 1, setOf("--exclude", "--exclude-dir"), false)
}

// cargoTestDataArguments masks a literal positional test-name filter of
// `cargo test` when every preceding option has known safe arity.
func cargoTestDataArguments(seg []dataToken) []dataReplacement {
	if len(seg) < 3 || seg[1].value != "test" {
		return nil
	}
	for i := 2; i < len(seg); i++ {
		w := seg[i].value
		if w == "--" {
			return nil
		}
		if !strings.HasPrefix(w, "-") {
			if seg[i].literal {
				return appendWholeWordMask(nil, seg, i)
			}
			return nil
		}
		if !seg[i].literal {
			return nil
		}
		flag, _, attached := strings.Cut(w, "=")
		if cargoTestSwitches[flag] {
			continue
		}
		if cargoTestValueFlags[flag] {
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
	return nil
}

// hoxiCodeIndexDataArguments masks literal search queries and symbol names of
// `hoxi code-index <subcmd>` while keeping `-dir`/`--dir`/`-path`/`--path` unmasked.
func hoxiCodeIndexDataArguments(seg []dataToken) []dataReplacement {
	if len(seg) < 4 || (seg[1].value != "code-index" && seg[1].value != "codeindex") {
		return nil
	}
	sub := seg[2].value
	out := flagValueReplacements(seg, 3, setOf("-q", "--q", "-query", "--query", "-symbol", "--symbol"), false)
	if !hoxiCodeIndexQuerySubs[sub] {
		return out
	}
	for i := 3; i < len(seg); i++ {
		w := seg[i].value
		if w == "--" {
			if i+1 < len(seg) && seg[i+1].literal {
				out = appendWholeWordMask(out, seg, i+1)
			}
			break
		}
		if strings.HasPrefix(w, "-") {
			if !strings.Contains(w, "=") && i+1 < len(seg) && (w == "-dir" || w == "--dir" || w == "-path" || w == "--path" || w == "-limit" || w == "--limit" || w == "-depth" || w == "--depth" || w == "-q" || w == "--q" || w == "-query" || w == "--query" || w == "-symbol" || w == "--symbol") {
				i++
			}
			continue
		}
		out = appendWholeWordMask(out, seg, i)
		break
	}
	return out
}

// xargsSearchInnerSeg unwraps `xargs [safe-flags] <grep|egrep|fgrep|rg> ...`
// for data-argument masking only, returning the inner search segment so literal
// search patterns (e.g. `git ls-files | xargs grep "sudo"`) are masked while
// `-f` pattern files, path operands, and unsafe flags stay unmasked.
func xargsSearchInnerSeg(seg []dataToken) ([]dataToken, bool) {
	if len(seg) < 2 || filepath.Base(seg[0].value) != "xargs" {
		return nil, false
	}
	i := 1
	for i < len(seg) {
		if !seg[i].literal {
			return nil, false
		}
		a := seg[i].value
		if a == "--" {
			i++
			break
		}
		if a == "-0" || a == "--null" || a == "-r" || a == "--no-run-if-empty" || a == "-t" || a == "--verbose" {
			i++
			continue
		}
		if a == "-n" || a == "-L" || a == "-P" || a == "-s" {
			if i+1 >= len(seg) || !seg[i+1].literal || !positiveIntRe.MatchString(seg[i+1].value) {
				return nil, false
			}
			i += 2
			continue
		}
		if xargsSearchAttachedFlagRe.MatchString(a) {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			return nil, false
		}
		break
	}
	if i >= len(seg) || !seg[i].literal {
		return nil, false
	}
	base := filepath.Base(seg[i].value)
	if base != "grep" && base != "egrep" && base != "fgrep" && base != "rg" {
		return nil, false
	}
	if base == "rg" {
		for _, tok := range seg[i+1:] {
			if rgExecRe.MatchString(tok.value) {
				return nil, false
			}
		}
	}
	return seg[i:], true
}

// maskCasePatternLiterals replaces pure literal (non-expanding) POSIX `case`
// pattern labels inside balanced `case ... in ... esac` blocks with Q so
// pattern literals like `sudo)` do not false-fire destructive/privilege regexes
// while arm bodies, `case <word>`, expanding patterns (`$VAR`/`$(...)`), and
// unclosed `case` statements stay completely unmasked.
func maskCasePatternLiterals(s string) string {
	if !strings.Contains(s, "case") || !strings.Contains(s, "esac") || strings.Contains(s, "<<") {
		return s
	}
	type frame struct {
		state   int
		sub     int
		pStart  int
		hasExp  bool
		pending [][2]int
	}
	type subF struct {
		kind   byte
		depth  int
		fromDQ bool
	}
	var cStack []frame
	var sStack []subF
	var spans [][2]int
	var quote byte
	atSegStart := true

	top := func() *frame {
		if len(cStack) == 0 || cStack[len(cStack)-1].sub != len(sStack) {
			return nil
		}
		return &cStack[len(cStack)-1]
	}
	readWord := func(start int) (string, int, bool) {
		j := start
		for j < len(s) {
			c := s[j]
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ';' || c == '&' || c == '|' || c == '(' || c == ')' {
				break
			}
			if c == '\'' || c == '"' || c == '\\' || c == '$' || c == '`' {
				return "", start, false
			}
			j++
		}
		if j == start {
			return "", start, false
		}
		return s[start:j], j, true
	}

	for i := 0; i < len(s); i++ {
		c := s[i]
		next := byte(0)
		if i+1 < len(s) {
			next = s[i+1]
		}
		if f := top(); f != nil && f.state == caseStateInPattern && (c == '$' || c == '`') {
			f.hasExp = true
		}
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			}
			continue
		}
		if c == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if quote == '"' {
			if c == '$' && next == '(' {
				sStack = append(sStack, subF{kind: '(', depth: 1, fromDQ: true})
				quote = 0
				atSegStart = true
				i++
			} else if c == '`' {
				sStack = append(sStack, subF{kind: '`', fromDQ: true})
				quote = 0
				atSegStart = true
			} else if c == '"' {
				quote = 0
			}
			continue
		}

		f := top()
		if f != nil {
			switch f.state {
			case caseStateExpectWord:
				if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
					continue
				}
				f.state = caseStateScanWord
			case caseStateScanWord:
				if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
					f.state = caseStateExpectIn
					continue
				}
			case caseStateExpectIn:
				if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
					continue
				}
				if w, end, ok := readWord(i); ok && w == "in" {
					f.state = caseStateInPattern
					f.pStart = end
					f.hasExp = false
					i = end - 1
					continue
				}
				return s
			case caseStateInPattern:
				if strings.TrimSpace(s[f.pStart:i]) == "" {
					if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
						continue
					}
					if c == '(' {
						f.pStart = i + 1
						continue
					}
					if w, end, ok := readWord(i); ok && w == "esac" {
						spans = append(spans, f.pending...)
						cStack = cStack[:len(cStack)-1]
						atSegStart = false
						i = end - 1
						continue
					}
				}
				if c == ')' {
					if !f.hasExp {
						p0, p1 := f.pStart, i
						for p0 < p1 && (s[p0] == ' ' || s[p0] == '\t' || s[p0] == '\r' || s[p0] == '\n') {
							p0++
						}
						for p1 > p0 && (s[p1-1] == ' ' || s[p1-1] == '\t' || s[p1-1] == '\r' || s[p1-1] == '\n') {
							p1--
						}
						if p0 < p1 && s[p0:p1] != "esac" {
							f.pending = append(f.pending, [2]int{p0, p1})
						}
					}
					f.state = caseStateInBody
					atSegStart = true
					continue
				}
			}
		}

		if c == '#' && atSegStart {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			atSegStart = true
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' {
			continue
		}
		if atSegStart && (f == nil || f.state == caseStateInBody) {
			if w, end, ok := readWord(i); ok {
				if w == "case" {
					cStack = append(cStack, frame{state: caseStateExpectWord, sub: len(sStack)})
					atSegStart = false
					i = end - 1
					continue
				}
				if w == "esac" && f != nil && f.state == caseStateInBody {
					spans = append(spans, f.pending...)
					cStack = cStack[:len(cStack)-1]
					atSegStart = false
					i = end - 1
					continue
				}
				if caseLeadingIntroKeywords[w] {
					i = end - 1
					continue
				}
			}
			if c != '\n' && c != ';' {
				atSegStart = false
			}
		}

		switch {
		case c == '\'' || c == '"':
			quote = c
		case f != nil && f.state == caseStateInBody && c == ';' && next == ';':
			i++
			if i+1 < len(s) && s[i+1] == '&' {
				i++
			}
			f.state = caseStateInPattern
			f.pStart = i + 1
			f.hasExp = false
			atSegStart = true
		case f != nil && f.state == caseStateInBody && c == ';' && next == '&':
			i++
			f.state = caseStateInPattern
			f.pStart = i + 1
			f.hasExp = false
			atSegStart = true
		case c == '$' && next == '(':
			sStack = append(sStack, subF{kind: '(', depth: 1})
			atSegStart = true
			i++
		case c == '(':
			if len(sStack) > 0 && sStack[len(sStack)-1].kind == '(' {
				sStack[len(sStack)-1].depth++
			}
		case c == ')':
			if len(sStack) > 0 && sStack[len(sStack)-1].kind == '(' {
				topS := &sStack[len(sStack)-1]
				topS.depth--
				if topS.depth == 0 {
					fromDQ := topS.fromDQ
					sStack = sStack[:len(sStack)-1]
					if fromDQ {
						quote = '"'
					}
					atSegStart = !fromDQ
				}
			}
		case c == '`':
			if len(sStack) > 0 && sStack[len(sStack)-1].kind == '`' {
				fromDQ := sStack[len(sStack)-1].fromDQ
				sStack = sStack[:len(sStack)-1]
				if fromDQ {
					quote = '"'
				}
				atSegStart = !fromDQ
			} else {
				sStack = append(sStack, subF{kind: '`'})
				atSegStart = true
			}
		case (c == '&' && next == '&') || (c == '|' && (next == '|' || next == '&')):
			atSegStart = true
			i++
		case c == '|' || c == ';' || c == '\n':
			atSegStart = true
		case c == '&' && (i == 0 || s[i-1] != '>') && next != '>':
			atSegStart = true
		}
	}
	if len(cStack) != 0 || len(sStack) != 0 || quote != 0 || len(spans) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, sp := range spans {
		if sp[0] < last || sp[1] > len(s) {
			return s
		}
		b.WriteString(s[last:sp[0]])
		b.WriteString(maskedDataArgument)
		last = sp[1]
	}
	b.WriteString(s[last:])
	return b.String()
}
