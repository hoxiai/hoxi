package shellpolicy

import (
	"regexp"
	"strings"
)

var (
	inlineSafeNodeDisableWarnRe = regexp.MustCompile(`^--disable-warning=[A-Za-z0-9_.-]+$`)
	inlineSafeNodeHeapSizeRe    = regexp.MustCompile(`^--max-old-space-size=[0-9]+$`)

	safePyStringCalls = setOf(
		"read_text", "strip", "lstrip", "rstrip", "lower", "upper", "title",
		"capitalize", "casefold", "swapcase", "decode", "join", "format",
		"replace", "as_posix", "str", "repr", "dumps", "readline", "read",
		"sub", "group",
	)
	safePyStringAttrs = setOf("name", "stem", "suffix")
	pyPathClassNames  = setOf("Path", "PurePath", "PosixPath", "WindowsPath", "PurePosixPath", "PureWindowsPath", "pathlib")
)

func isInlineSafeNodeFlag(w string) bool {
	if inlineSafeNodeFlags[w] {
		return true
	}
	switch w {
	case "--experimental-strip-types", "--enable-source-maps", "--no-deprecation":
		return true
	}
	return inlineSafeNodeDisableWarnRe.MatchString(w) || inlineSafeNodeHeapSizeRe.MatchString(w)
}

// attachedInlineCode splits interpreter options without serializing argv back
// into shell text. The same helper feeds both the capability judge and masking.
func attachedInlineCode(family, word string) (prefix, code string, ok bool) {
	prefixes := []string{}
	switch family {
	case "node", "bun":
		if word == "-pe" || word == "-ep" {
			return "", "", false
		}
		prefixes = []string{"--eval=", "--print=", "-e", "-p"}
	case "python", "python3":
		prefixes = []string{"-c"}
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(word, prefix) && (len(word) > len(prefix) || strings.HasSuffix(prefix, "=")) {
			return prefix, word[len(prefix):], true
		}
	}
	return "", "", false
}

func inlineScriptTrailingArgsSafe(seg, family string, spans []shellWordSpan, start int) bool {
	positional := family != "node"
	for k := start; k < len(spans); k++ {
		w := spans[k].word
		if devNullWordRe.MatchString(w) || dupStreamWordRe.MatchString(w) {
			continue
		}
		if redirectWordRe.MatchString(w) && k+1 < len(spans) && spans[k+1].word == "/dev/null" {
			k++
			continue
		}
		if strings.ContainsAny(seg[spans[k].start:spans[k].end], "$`<>") {
			return false
		}
		if !positional && w == "--" {
			positional = true
			continue
		}
		if !positional && strings.HasPrefix(w, "-") {
			if !isInlineSafeNodeFlag(w) {
				return false
			}
			continue
		}
		positional = true
	}
	return true
}

// hasUnsafePathlibReplace reports whether any `.replace(...)` call in Python
// code that mentions `pathlib`/`Path` could be a file-moving `Path.replace`
// rather than `str.replace(old, new[, count])`.
func hasUnsafePathlibReplace(toks []inlineTok, pathVars map[string][]string) bool {
	pathAliases := map[string]bool{}
	for name := range pathVars {
		pathAliases[name] = true
	}
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.kind == "id" && t.val == "class" {
			return true
		}
		// Track `from pathlib import Path as P` or `import pathlib as pl`
		if t.kind == "id" && t.val == "as" && i+1 < len(toks) && toks[i+1].kind == "id" {
			pathAliases[toks[i+1].val] = true
		}
		// Track `x = Path(...)` / `x = pathlib...` / `x = Path`
		if t.kind == "id" && i+2 < len(toks) && toks[i+1].kind == "op" && toks[i+1].val == "=" {
			rhs := toks[i+2]
			if rhs.kind == "id" && (pyPathClassNames[rhs.val] || pathAliases[rhs.val]) {
				// `s = p.read_text()` is string-valued, not a Path object.
				if !(i+4 < len(toks) && toks[i+3].kind == "op" && toks[i+3].val == "." &&
					toks[i+4].kind == "id" && (safePyStringCalls[toks[i+4].val] || safePyStringAttrs[toks[i+4].val])) {
					pathAliases[t.val] = true
				}
			}
		}
	}
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.kind != "id" || t.val != "replace" {
			continue
		}
		if i == 0 || toks[i-1].kind != "op" || toks[i-1].val != "." {
			continue
		}
		if i+1 >= len(toks) || toks[i+1].kind != "op" || toks[i+1].val != "(" {
			return true
		}
		closeIdx := matchingCloseParen(toks, i+1)
		if closeIdx >= len(toks) {
			return true
		}
		args, ok := splitCallArgs(toks[i+2 : closeIdx])
		if !ok || (len(args) != 2 && len(args) != 3) {
			return true
		}
		for _, arg := range args {
			if len(arg) == 0 {
				return true
			}
			if _, _, isKW := isKeywordArg(arg); isKW {
				return true
			}
			if arg[0].kind == "op" && (arg[0].val == "*" || arg[0].val == "**") {
				return true
			}
		}
		if i < 2 {
			return true
		}
		recv := toks[i-2]
		switch recv.kind {
		case "str":
			continue
		case "id":
			isAttr := i >= 3 && toks[i-3].kind == "op" && toks[i-3].val == "."
			if isAttr {
				if safePyStringAttrs[recv.val] {
					continue
				}
				return true
			}
			if pyPathClassNames[recv.val] || pathAliases[recv.val] || (len(recv.val) > 0 && recv.val[0] >= 'A' && recv.val[0] <= 'Z') {
				return true
			}
		case "op":
			if recv.val != ")" {
				return true
			}
			openIdx := matchingOpenParen(toks, i-2)
			if openIdx <= 0 || toks[openIdx-1].kind != "id" || !safePyStringCalls[toks[openIdx-1].val] {
				return true
			}
		default:
			return true
		}
	}
	return false
}

func matchingOpenParen(toks []inlineTok, closeIdx int) int {
	depth := 0
	for i := closeIdx; i >= 0; i-- {
		if toks[i].kind == "op" {
			if toks[i].val == ")" {
				depth++
			} else if toks[i].val == "(" {
				depth--
				if depth == 0 {
					return i
				}
			}
		}
	}
	return -1
}
