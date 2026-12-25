package shellpolicy

import (
	"path/filepath"
	"strings"
)

func classifyTrustedDynamicRisk(acc *highRiskAccumulator, command string, depth int) {
	if depth > trustedPipedScriptMaxDepth {
		acc.nonExemptable = true
		return
	}
	text := command
	ctx := &unattendedCtx{codeJudge: trustedInlineCodeJudge, allowAnyNodeFlags: true}
	if names, ok := shellExpansionNames(text); ok {
		for _, name := range names {
			ctx.credRef = ctx.credRef || isCredentialEnvName(name)
		}
	}
	expanded, status := concretizeLiterals(text)
	switch status {
	case constSecret:
		classifyBashHighRiskCommand(acc, expanded, "")
		text = expanded
	case constApplied:
		text = expanded
	}
	sc, ok := parseUnattendedScript(text)
	if !ok {
		acc.floor("shell_parse_failed")
		return
	}
	j := trustedJudge{ctx: ctx, depth: depth, fullSrc: text}
	classifyDynamicScript(acc, j, sc, text, 0)
	if ctx.envDump || ctx.credRef {
		acc.add(HighRiskExemptionEnvSecrets)
	}
	if ctx.network && (ctx.envDump || ctx.credRef || acc.cats[HighRiskExemptionEnvSecrets] || acc.cats[HighRiskExemptionSystemCredentials]) {
		acc.add(HighRiskExemptionCredentialEgress)
	}
}

func classifyDynamicScript(acc *highRiskAccumulator, j trustedJudge, sc *uScript, src string, depth int) {
	for name := range sc.vars {
		if name == indirectExpansion {
			acc.add(HighRiskExemptionEnvSecrets)
			acc.add(HighRiskExemptionDynamicExec)
		} else if isCredentialEnvName(name) {
			j.ctx.credRef = true
		}
	}
	if !sc.dataOnly {
		for i, seg := range sc.segs {
			var prev *uSeg
			if i > 0 {
				prev = sc.segs[i-1]
			}
			classifyDynamicSegment(acc, j, seg, prev, src, depth)
		}
	}
	for _, child := range sc.children {
		if child.src != "" && !child.dataOnly && depth < trustedPipedScriptMaxDepth {
			classifyBashHighRiskCommand(acc, child.src, "")
		}
		classifyDynamicScript(acc, j, child, child.src, depth+1)
	}
}

func classifyDynamicSegment(acc *highRiskAccumulator, j trustedJudge, seg, prev *uSeg, src string, depth int) {
	if rawWords, _ := unwrapUnattendedWrappers(stripTrustedSegPrefix(seg.words)); len(rawWords) > 0 {
		checkWords := rawWords
		if !checkWords[0].dynamic {
			b := strings.ToLower(filepath.Base(normalizeAbsoluteTool(checkWords[0].text)))
			if b == "sudo" || b == "doas" {
				texts := make([]string, len(checkWords))
				for idx, w := range checkWords {
					texts[idx] = w.text
				}
				rem := unwrapPrivilegePrefix(texts)
				if len(rem) > 0 && isGlobCommandWord(rem[0]) {
					acc.floor("glob_command_word")
					return
				}
			} else if isGlobCommandWord(checkWords[0].text) {
				acc.floor("glob_command_word")
				return
			}
		}
	}
	if seg.pipedIn && segPipesIntoShell(seg) && !j.knownPipedScript(prev) {
		classifyPipedPrev(acc, j, prev)
	}
	switch cat := unattendedSegCategory(seg, depth, j.ctx); cat {
	case "", unattendedCategoryTool, unattendedCategoryEdit:
		return
	case unattendedCategoryPublish:
		if !isPlainGitPushSeg(seg) {
			acc.add(HighRiskExemptionPublishDeploy)
		}
	case unattendedCategoryPriv:
		acc.add(HighRiskExemptionPrivilegeSystem)
	case unattendedCategoryEgress:
		acc.add(HighRiskExemptionCredentialEgress)
	case unattendedCategorySecret:
		classifyDynamicSecretSeg(acc, seg)
	case unattendedCategoryDynamic:
		if seg.pipedIn {
			unpiped := *seg
			unpiped.pipedIn = false
			if unattendedSegCategory(&unpiped, depth, j.ctx) == "" {
				if !j.knownPipedScript(prev) {
					classifyPipedPrev(acc, j, prev)
				}
				return
			}
		}
		lenient := &unattendedCtx{codeJudge: func(string, string) string { return "" }, allowAnyNodeFlags: true}
		if unattendedSegCategory(seg, depth, lenient) == "" {
			// osascript `do shell script`: executes shell and can prompt for admin privileges.
			acc.add(HighRiskExemptionPrivilegeSystem)
			acc.add(HighRiskExemptionDynamicExec)
			return
		}
		if executesUnknownText(seg, src, j.fullSrc) {
			words, _ := unwrapUnattendedWrappers(stripTrustedSegPrefix(seg.words))
			if len(words) > 0 && words[0].dynamic && src != "" && words[0].start >= 0 && words[0].end <= len(src) && words[0].start < words[0].end {
				raw := src[words[0].start:words[0].end]
				if (assignsReferencedVar(src, raw) || (j.fullSrc != "" && j.fullSrc != src && assignsReferencedVar(j.fullSrc, raw))) && !isSafeVarDirLiteralBinaryWord(raw, j.fullSrc) {
					// Includes both obfuscated names and unresolved local SDK paths.
					acc.floor("dynamic_executable_path")
					return
				}
			}
			acc.add(HighRiskExemptionDynamicExec)
		}
	default:
		acc.nonExemptable = true
	}
}

func segPipesIntoShell(seg *uSeg) bool {
	words := stripTrustedSegPrefix(seg.words)
	for len(words) > 0 && !words[0].dynamic {
		base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(words[0].text)))
		if base == "sudo" || base == "doas" || base == "nohup" || base == "time" || base == "exec" || base == "command" {
			words = words[1:]
			for len(words) > 0 && !words[0].dynamic && strings.HasPrefix(words[0].text, "-") {
				words = words[1:]
			}
			continue
		}
		return unattendedShells[base]
	}
	return false
}

func classifyDynamicSecretSeg(acc *highRiskAccumulator, seg *uSeg) {
	var parts []string
	for _, w := range seg.words {
		parts = append(parts, w.text)
	}
	joined := strings.Join(parts, " ")
	beforeCats := len(acc.cats)
	beforeNE := acc.nonExemptable
	classifyBashForm(acc, joined, "")
	if !acc.nonExemptable && len(acc.cats) == beforeCats && !beforeNE {
		// Keychain CLI (`security find-generic-password`, etc.) or other secret command.
		acc.add(HighRiskExemptionSystemCredentials)
	}
}

func classifyPipedPrev(acc *highRiskAccumulator, j trustedJudge, prev *uSeg) {
	acc.add(HighRiskExemptionDynamicExec)
	if prev == nil {
		return
	}
	words, cat := unwrapUnattendedWrappers(stripTrustedSegPrefix(prev.words))
	if cat != "" || len(words) < 2 {
		return
	}
	for _, w := range words {
		if w.dynamic || w.procSub {
			return
		}
	}
	base := strings.ToLower(filepath.Base(words[0].text))
	var payload string
	switch base {
	case "printf":
		if len(words) == 2 && !strings.HasPrefix(words[1].text, "-") && !strings.Contains(words[1].text, "%") && !hasOpaquePrintEscape(words[1].text) {
			payload = words[1].text
		}
	case "echo":
		args := make([]string, 0, len(words)-1)
		for _, w := range words[1:] {
			args = append(args, w.text)
		}
		i := 0
		for i < len(args) && strings.HasPrefix(args[i], "-") && len(args[i]) > 1 {
			if strings.Trim(args[i][1:], "nE") != "" {
				return
			}
			i++
		}
		text := strings.Join(args[i:], " ")
		if !hasOpaquePrintEscape(text) {
			payload = text
		}
	}
	if strings.TrimSpace(payload) != "" {
		classifyBashHighRiskCommand(acc, payload, "")
		classifyTrustedDynamicRisk(acc, payload, j.depth+1)
	}
}

// opacityCoveredByExemptions reports whether a command that passed all high-risk
// exemption checks in auto mode is ONLY opaque because of exempted features
// (dynamic execution, credential env/env-dump reads, credential cd, or dynamic
// delete targets).
func opacityCoveredByExemptions(item map[string]interface{}, worktree string, cats []string, exemptSet map[string]bool) bool {
	if exemptSet[HighRiskExemptionDynamicExec] {
		for _, c := range cats {
			if c == HighRiskExemptionDynamicExec {
				return true
			}
		}
	}
	req := parsePermissionRequest(item)
	worktree = req.resolveWorktree(worktree)
	candidates := opacityCandidates(item)
	if len(candidates) == 0 {
		return false
	}
	for _, cmd := range candidates {
		masked := maskExemptedOpaqueCommand(cmd, exemptSet)
		if isOpaqueShellCommandWith(masked, worktree, scriptTrustReadOnly) {
			return false
		}
	}
	return true
}

func maskExemptedOpaqueCommand(cmd string, exemptSet map[string]bool) string {
	s := unwrapSandboxCommand(cmd)
	if exemptSet[HighRiskExemptionEnvSecrets] {
		s = replaceCredentialEnvExpansions(s)
	}
	if exemptSet[HighRiskExemptionEnvSecrets] ||
		exemptSet[HighRiskExemptionSystemCredentials] ||
		exemptSet[HighRiskExemptionPrivilegeSystem] ||
		exemptSet[HighRiskExemptionDestructiveDelete] {
		s = maskExemptedOpaqueSegments(s, exemptSet)
	}
	return s
}

func replaceCredentialEnvExpansions(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			}
			b.WriteByte(c)
			continue
		}
		if c == '\\' && i+1 < len(s) {
			b.WriteByte(c)
			b.WriteByte(s[i+1])
			i++
			continue
		}
		if quote == '"' {
			if c == '"' {
				quote = 0
				b.WriteByte(c)
				continue
			}
		} else if c == '\'' || c == '"' {
			quote = c
			b.WriteByte(c)
			continue
		}
		if c == '$' && i+1 < len(s) {
			next := s[i+1]
			if next == '{' {
				if closeIdx := strings.IndexByte(s[i+2:], '}'); closeIdx > 0 {
					inner := s[i+2 : i+2+closeIdx]
					name := inner
					if strings.HasPrefix(name, "!") || strings.HasPrefix(name, "#") {
						name = name[1:]
					}
					j := 0
					for j < len(name) && isEnvIdentChar(name[j], j == 0) {
						j++
					}
					if j > 0 && isCredentialEnvName(name[:j]) {
						b.WriteString("HOXI_EXEMPT_CRED")
						i = i + 2 + closeIdx
						continue
					}
				}
			} else if isEnvIdentChar(next, true) {
				j := i + 1
				for j < len(s) && isEnvIdentChar(s[j], j == i+1) {
					j++
				}
				if isCredentialEnvName(s[i+1 : j]) {
					b.WriteString("HOXI_EXEMPT_CRED")
					i = j - 1
					continue
				}
			}
		}
		b.WriteByte(c)
	}
	return b.String()
}

func maskExemptedOpaqueSegments(cmd string, exemptSet map[string]bool) string {
	segs := splitConstSegments(cmd)
	if len(segs) == 0 {
		return cmd
	}
	var b strings.Builder
	last := 0
	changed := false
	for _, seg := range segs {
		raw := strings.TrimSpace(seg.text(cmd))
		if replacement, ok := rewriteExemptedOpaqueSegment(raw, exemptSet); ok {
			b.WriteString(cmd[last:seg.start])
			b.WriteString(replacement)
			last = seg.end
			changed = true
		}
	}
	if !changed {
		return cmd
	}
	b.WriteString(cmd[last:])
	return b.String()
}

func rewriteExemptedOpaqueSegment(raw string, exemptSet map[string]bool) (string, bool) {
	if raw == "" || strings.Contains(raw, "$(") || strings.Contains(raw, "`") || strings.Contains(raw, "<(") || strings.Contains(raw, ">(") {
		return "", false
	}
	words := stripShellKeywords(shellWords(raw))
	for len(words) > 0 && envVarAssignmentWordRe.MatchString(words[0]) {
		words = words[1:]
	}
	if len(words) == 0 {
		return "", false
	}
	base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(words[0])))
	if exemptSet[HighRiskExemptionEnvSecrets] {
		if base == "env" && len(words) == 1 {
			return "true", true
		}
		if base == "printenv" {
			return "true", true
		}
		if base == "export" && (len(words) == 1 || (len(words) == 2 && words[1] == "-p")) {
			return "true", true
		}
	}
	if exemptSet[HighRiskExemptionSystemCredentials] && base == "cd" {
		var tmp highRiskAccumulator
		classifyCDTarget(&tmp, words[1:], "")
		if !tmp.nonExemptable && tmp.cats[HighRiskExemptionSystemCredentials] {
			return "true", true
		}
	}
	if exemptSet[HighRiskExemptionPrivilegeSystem] {
		// Strip only the sudo/doas/su wrapper so inner commands (e.g. an opaque
		// python3 -c script) are still judged by auto mode's opacity rules.
		if base == "sudo" || base == "doas" {
			if rest := stripPrivilegePrefixRaw(raw, base); rest != "" {
				return rest, true
			}
			return "true", true
		}
		if base == "su" {
			if inner := extractSuCScriptArg(words[1:]); inner != "" {
				return inner, true
			}
			return "true", true
		}
	}
	if exemptSet[HighRiskExemptionDestructiveDelete] {
		if base == "rm" || base == "rmdir" || base == "unlink" || base == "shred" || base == "truncate" || base == "srm" {
			return "true", true
		}
	}
	return "", false
}

func stripPrivilegePrefixRaw(raw, base string) string {
	spans := scanShellWordSpans(raw)
	i := 0
	for i < len(spans) {
		w := strings.TrimSpace(raw[spans[i].start:spans[i].end])
		if shellKeywords[w] || envVarAssignmentWordRe.MatchString(w) {
			i++
			continue
		}
		break
	}
	if i >= len(spans) {
		return ""
	}
	i++ // skip sudo/doas itself
	for i < len(spans) {
		w := strings.TrimSpace(raw[spans[i].start:spans[i].end])
		if w == "--" {
			i++
			break
		}
		if strings.HasPrefix(w, "-") {
			if base == "sudo" && sudoValueFlags[w] && i+1 < len(spans) {
				i += 2
				continue
			}
			if base == "doas" && (w == "-u" || w == "-C") && i+1 < len(spans) {
				i += 2
				continue
			}
			i++
			continue
		}
		if envVarAssignmentWordRe.MatchString(w) {
			i++
			continue
		}
		break
	}
	if i >= len(spans) {
		return ""
	}
	return strings.TrimSpace(raw[spans[i].start:])
}

var sudoValueFlags = setOf("-u", "-g", "-C", "-h", "-p", "-r", "-t", "-T", "-U", "-D")

func unwrapPrivilegePrefix(words []string) []string {
	if len(words) == 0 {
		return nil
	}
	base := strings.ToLower(filepath.Base(normalizeAbsoluteTool(words[0])))
	i := 1
	for i < len(words) {
		w := words[i]
		if w == "--" {
			i++
			break
		}
		if strings.HasPrefix(w, "-") {
			if base == "sudo" && sudoValueFlags[w] && i+1 < len(words) {
				i += 2
				continue
			}
			if base == "doas" && (w == "-u" || w == "-C") && i+1 < len(words) {
				i += 2
				continue
			}
			i++
			continue
		}
		if envVarAssignmentWordRe.MatchString(w) {
			i++
			continue
		}
		break
	}
	if i >= len(words) {
		return nil
	}
	rest := words[i:]
	if unwrapped, _, ok := unwrapCommandPrefixes(rest); ok && len(unwrapped) > 0 {
		return unwrapped
	}
	return rest
}

func extractShellCScriptArg(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return ""
		}
		if a == "-o" || a == "+o" {
			i++
			continue
		}
		if a == "-c" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a[1:], "c")) {
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		}
		if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
			return ""
		}
	}
	return ""
}

func extractSuCScriptArg(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-c" || a == "--command" {
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		}
		if strings.HasPrefix(a, "--command=") {
			return strings.TrimPrefix(a, "--command=")
		}
	}
	return ""
}
