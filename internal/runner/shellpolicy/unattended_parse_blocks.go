package shellpolicy

import "strings"

// Block/expression helpers for uParser (`case … in … esac`, `(( … ))` /
// `$(( … ))` arithmetic, `${ … }` parameter bodies). Mirrors the matching
// methods in web/src/policy/unattended-shell.js.

func (p *uParser) isLeadKeywordPosition() bool {
	for _, w := range p.cur.words {
		if w.dynamic || !uCaseLeadKeywords[w.text] {
			return false
		}
	}
	return true
}

func (p *uParser) readCasePattern() bool {
	for p.i < len(p.s) {
		c := p.s[p.i]
		if c == ' ' || c == '\t' || c == '\r' {
			p.i++
			continue
		}
		if c == '\n' {
			p.i++
			if !p.readHeredocBodies() {
				return false
			}
			continue
		}
		if c == '#' {
			for p.i < len(p.s) && p.s[p.i] != '\n' {
				p.i++
			}
			continue
		}
		if c == '\\' && p.i+1 < len(p.s) && p.s[p.i+1] == '\n' {
			p.i += 2
			continue
		}
		break
	}
	if p.i >= len(p.s) {
		return false
	}
	if strings.HasPrefix(p.s[p.i:], "esac") {
		after := p.i + 4
		if after == len(p.s) || strings.IndexByte(" \t\r\n;&|()#<>", p.s[after]) >= 0 {
			p.i = after
			p.caseFrames = p.caseFrames[:len(p.caseFrames)-1]
			return true
		}
	}
	if p.s[p.i] == '(' {
		p.i++
	}
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == '\\':
			if p.i+1 < len(p.s) {
				p.i += 2
			} else {
				p.i++
			}
		case c == '\'':
			end := strings.IndexByte(p.s[p.i+1:], '\'')
			if end < 0 {
				return false
			}
			p.i += end + 2
		case c == '"':
			p.i++
			if !p.readDouble('"') {
				return false
			}
			p.word.Reset()
			p.inWord, p.dyn, p.proc = false, false, false
		case c == '$':
			if !p.readDollar(false) {
				return false
			}
			p.word.Reset()
			p.inWord, p.dyn, p.proc = false, false, false
		case c == '`':
			if !p.readBacktick() {
				return false
			}
			p.word.Reset()
			p.inWord, p.dyn, p.proc = false, false, false
		case c == '\n':
			p.i++
			if !p.readHeredocBodies() {
				return false
			}
		case c == ')':
			p.i++
			p.word.Reset()
			p.inWord, p.dyn, p.proc = false, false, false
			p.caseFrames[len(p.caseFrames)-1].state = caseStateBody
			return true
		default:
			p.i++
		}
	}
	return false
}

// readArithmetic scans a `(( … ))` or `$(( … ))` body starting right after `((`.
// Only nested substitutions run; bare identifiers are recorded in vars so
// credential names stay visible. Returns false when no adjacent closing `))`
// matches at depth 0 (so the caller can fall back to a subshell/`$(…)`).
func (p *uParser) readArithmetic(start int) bool {
	sub := newUParser(p.s)
	sub.i = start
	parenDepth := 0
	for sub.i < len(sub.s) {
		c := sub.s[sub.i]
		switch {
		case c == '\\':
			if sub.i+1 < len(sub.s) {
				sub.i += 2
			} else {
				sub.i++
			}
		case c == '\'':
			end := strings.IndexByte(sub.s[sub.i+1:], '\'')
			if end < 0 {
				return false
			}
			sub.i += end + 2
		case c == '"':
			sub.i++
			if !sub.readDouble('"') {
				return false
			}
		case c == '$':
			if !sub.readDollar(false) {
				return false
			}
		case c == '`':
			if !sub.readBacktick() {
				return false
			}
		case c == '(':
			parenDepth++
			sub.i++
		case c == ')':
			if parenDepth > 0 {
				parenDepth--
				sub.i++
				continue
			}
			if sub.peek(1) != ')' {
				return false
			}
			sub.out.dataOnly = true
			p.out.children = append(p.out.children, sub.out)
			p.i = sub.i + 2
			return true
		case isNameByte(c):
			prevDigit := sub.i > start && sub.s[sub.i-1] >= '0' && sub.s[sub.i-1] <= '9'
			j := sub.i + 1
			for j < len(sub.s) && (isNameByte(sub.s[j]) || (sub.s[j] >= '0' && sub.s[j] <= '9')) {
				j++
			}
			if !prevDigit {
				sub.out.vars[sub.s[sub.i:j]] = true
			}
			sub.i = j
		default:
			sub.i++
		}
	}
	return false
}

// readParamBody scans the body inside `${…}` in data context so embedded
// `$VAR`, `${…}`, `$(…)` and backticks are recorded without treating the
// parameter expansion text itself as a command.
func (p *uParser) readParamBody(inDouble bool) bool {
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == '\\':
			if p.i+1 < len(p.s) {
				p.i += 2
			} else {
				p.i++
			}
		case !inDouble && c == '\'':
			end := strings.IndexByte(p.s[p.i+1:], '\'')
			if end < 0 {
				return false
			}
			p.i += end + 2
		case !inDouble && c == '"':
			p.i++
			if !p.readDouble('"') {
				return false
			}
		case c == '$':
			if !p.readDollar(inDouble) {
				return false
			}
		case c == '`':
			if !p.readBacktick() {
				return false
			}
		default:
			p.i++
		}
	}
	return true
}

// braceEnd returns the index of the `}` closing a `${` whose body starts at
// start, or -1. When inDouble is true, single quotes outside `$(…)` are
// literal characters (matching POSIX double-quoted parameter expansion).
func braceEnd(s string, start int, inDouble bool) int {
	depth := 0
	parenDepth := 0
	var quote byte
	for i := start; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case c == '\\':
			i++
		case quote == '"':
			if c == '"' {
				quote = 0
			} else if c == '$' && i+1 < len(s) && s[i+1] == '(' {
				parenDepth++
				i++
			}
		case c == '\'':
			if !inDouble || parenDepth > 0 {
				quote = '\''
			}
		case c == '"':
			quote = '"'
		case c == '$' && i+1 < len(s) && s[i+1] == '(':
			parenDepth++
			i++
		case c == '(' && parenDepth > 0:
			parenDepth++
		case c == ')' && parenDepth > 0:
			parenDepth--
		case c == '{':
			depth++
		case c == '}':
			if depth == 0 && parenDepth == 0 {
				return i
			}
			if depth > 0 {
				depth--
			}
		}
	}
	return -1
}
