package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
)

type parsedAppSkillBlock struct {
	AppID            string
	Version          string
	SkillBody        string
	SkillSHA256      string
	DynamicRemainder string
	HasWrapper       bool
	FullStart        int
	FullEnd          int
}

var (
	xmlAttrRe = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_:-]*)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	// Fallback metadata line parsers inside <hoxi_work_app> when appId/version
	// are emitted as body headers rather than XML attributes (including the
	// host format "Active Work App: <Display Name> (ID: <appId>)").
	appBodyParentheticalIDRe = regexp.MustCompile(`(?im)^\s*(?:-\s*)?active\s+work\s+app\s*:.*?\(\s*id\s*:\s*([A-Za-z0-9][A-Za-z0-9_.-]{0,63})\s*\)`)
	appBodyIDRe              = regexp.MustCompile(`(?im)^\s*(?:-\s*)?(?:app[_\s-]?id|active\s+work\s+app|work[_\s-]?app|app)\s*[:=]\s*([A-Za-z0-9][A-Za-z0-9_.-]{0,63})\b`)
	appBodyVersionRe         = regexp.MustCompile(`(?im)^\s*(?:-\s*)?(?:pkg[_\s-]?version|app[_\s-]?version|version)\s*[:=]\s*v?([0-9]+\.[0-9]+(?:\.[0-9A-Za-z_.-]+)?)`)
)

func parseTagAttrs(openTag string) map[string]string {
	attrs := make(map[string]string)
	for _, m := range xmlAttrRe.FindAllStringSubmatch(openTag, -1) {
		if len(m) < 4 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(m[1]))
		v := m[2]
		if v == "" {
			v = m[3]
		}
		attrs[k] = strings.TrimSpace(v)
	}
	return attrs
}

func findTaggedSectionRange(s, tagName string) (start, openEnd, closeStart, end int, ok bool) {
	lower := strings.ToLower(s)
	openPrefix := "<" + strings.ToLower(tagName)
	closeTag := "</" + strings.ToLower(tagName) + ">"
	searchFrom := 0
	for {
		rel := strings.Index(lower[searchFrom:], openPrefix)
		if rel < 0 {
			return 0, 0, 0, 0, false
		}
		idx := searchFrom + rel
		afterName := idx + len(openPrefix)
		if afterName >= len(s) {
			return 0, 0, 0, 0, false
		}
		ch := s[afterName]
		if ch != '>' && ch != ' ' && ch != '\t' && ch != '\n' && ch != '\r' {
			searchFrom = afterName
			continue
		}
		gtRel := strings.IndexByte(s[afterName:], '>')
		if gtRel < 0 {
			return 0, 0, 0, 0, false
		}
		oEnd := afterName + gtRel + 1
		// Skip self-closing tags such as <hoxi_work_app ... />.
		if gtRel > 0 && s[afterName+gtRel-1] == '/' {
			searchFrom = oEnd
			continue
		}
		cRel := strings.Index(lower[oEnd:], closeTag)
		if cRel < 0 {
			return 0, 0, 0, 0, false
		}
		cStart := oEnd + cRel
		return idx, oEnd, cStart, cStart + len(closeTag), true
	}
}

// parseAppSkillBlock locates a <hoxi_work_app>...<primary_skill>...</primary_skill>...</hoxi_work_app>
// section (or a standalone <primary_skill>...</primary_skill> section) and
// extracts its (appId, version, sha256(primary_skill)) identity plus any
// non-skill dynamic lines inside <hoxi_work_app>.
func parseAppSkillBlock(text string) (parsedAppSkillBlock, bool) {
	if !strings.Contains(strings.ToLower(text), "<primary_skill") {
		return parsedAppSkillBlock{}, false
	}
	if wStart, wOpenEnd, wCloseStart, wEnd, ok := findTaggedSectionRange(text, "hoxi_work_app"); ok {
		inner := text[wOpenEnd:wCloseStart]
		if sStart, sOpenEnd, sCloseStart, sEnd, sOK := findTaggedSectionRange(inner, "primary_skill"); sOK {
			openTag := text[wStart:wOpenEnd]
			skillOpenTag := inner[sStart:sOpenEnd]
			wAttrs := parseTagAttrs(openTag)
			sAttrs := parseTagAttrs(skillOpenTag)

			skillBody := strings.TrimSpace(inner[sOpenEnd:sCloseStart])
			if skillBody == "" {
				return parsedAppSkillBlock{}, false
			}
			beforeSkill := strings.TrimSpace(inner[:sStart])
			afterSkill := strings.TrimSpace(inner[sEnd:])
			dynamic := joinPromptSections(beforeSkill, afterSkill)

			appID := firstNonEmptyStr(
				wAttrs["active"], wAttrs["id"], wAttrs["appid"], wAttrs["app"], wAttrs["name"],
				sAttrs["appid"], sAttrs["app"], sAttrs["id"],
			)
			if appID == "" && dynamic != "" {
				if m := appBodyParentheticalIDRe.FindStringSubmatch(dynamic); len(m) == 2 {
					appID = strings.TrimSpace(m[1])
				} else if m := appBodyIDRe.FindStringSubmatch(dynamic); len(m) == 2 {
					appID = strings.TrimSpace(m[1])
				}
			}
			if appID == "" {
				appID = firstNonEmptyStr(sAttrs["name"], "default")
			}
			version := firstNonEmptyStr(wAttrs["version"], wAttrs["ver"], sAttrs["version"], sAttrs["ver"])
			if version == "" && dynamic != "" {
				if m := appBodyVersionRe.FindStringSubmatch(dynamic); len(m) == 2 {
					version = strings.TrimSpace(m[1])
				}
			}
			sum := sha256.Sum256([]byte(skillBody))
			return parsedAppSkillBlock{
				AppID:            appID,
				Version:          version,
				SkillBody:        skillBody,
				SkillSHA256:      hex.EncodeToString(sum[:]),
				DynamicRemainder: dynamic,
				HasWrapper:       true,
				FullStart:        wStart,
				FullEnd:          wEnd,
			}, true
		}
	}

	// Standalone <primary_skill> without outer <hoxi_work_app> wrapper.
	if sStart, sOpenEnd, sCloseStart, sEnd, sOK := findTaggedSectionRange(text, "primary_skill"); sOK {
		skillOpenTag := text[sStart:sOpenEnd]
		sAttrs := parseTagAttrs(skillOpenTag)
		skillBody := strings.TrimSpace(text[sOpenEnd:sCloseStart])
		if skillBody == "" {
			return parsedAppSkillBlock{}, false
		}
		appID := firstNonEmptyStr(sAttrs["active"], sAttrs["appid"], sAttrs["app"], sAttrs["id"], sAttrs["name"], "default")
		version := firstNonEmptyStr(sAttrs["version"], sAttrs["ver"])
		sum := sha256.Sum256([]byte(skillBody))
		return parsedAppSkillBlock{
			AppID:       appID,
			Version:     version,
			SkillBody:   skillBody,
			SkillSHA256: hex.EncodeToString(sum[:]),
			HasWrapper:  false,
			FullStart:   sStart,
			FullEnd:     sEnd,
		}, true
	}
	return parsedAppSkillBlock{}, false
}

func escapeXMLAttrValue(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, `"`, "&quot;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}

func formatWorkAppInjectedHeader(appID, version string) string {
	var parts []string
	if id := strings.TrimSpace(appID); id != "" && id != "default" {
		parts = append(parts, fmt.Sprintf(`active="%s"`, escapeXMLAttrValue(id)))
	}
	if ver := strings.TrimSpace(version); ver != "" {
		parts = append(parts, fmt.Sprintf(`version="%s"`, escapeXMLAttrValue(ver)))
	}
	parts = append(parts, `skillInjected="true"`)
	return "<hoxi_work_app " + strings.Join(parts, " ") + " />"
}

func formatWorkAppInjectedWithDynamic(appID, version, dynamic string) string {
	dynamic = strings.TrimSpace(dynamic)
	if dynamic == "" {
		return formatWorkAppInjectedHeader(appID, version)
	}
	var parts []string
	if id := strings.TrimSpace(appID); id != "" && id != "default" {
		parts = append(parts, fmt.Sprintf(`active="%s"`, escapeXMLAttrValue(id)))
	}
	if ver := strings.TrimSpace(version); ver != "" {
		parts = append(parts, fmt.Sprintf(`version="%s"`, escapeXMLAttrValue(ver)))
	}
	parts = append(parts, `skillInjected="true"`)
	return "<hoxi_work_app " + strings.Join(parts, " ") + ">\n" + dynamic + "\n</hoxi_work_app>"
}

func appSkillCursorMatches(cur AppSkillCursor, parsed parsedAppSkillBlock) bool {
	return cur.SHA256 != "" &&
		cur.AppID == parsed.AppID &&
		cur.Version == parsed.Version &&
		cur.SHA256 == parsed.SkillSHA256
}

func workAppDynamicDigestToken(appID, dynamic string) string {
	id := strings.TrimSpace(appID)
	if id == "" {
		id = "default"
	}
	return "tag:hoxi_work_app_dyn_" + strings.ToLower(id) + "=" + cliSystemBlockDigest(dynamic)
}

func (s *Service) lookupAppSkillCursor(rec SessionRecord) (AppSkillCursor, bool) {
	if s == nil || strings.TrimSpace(rec.ID) == "" || strings.TrimSpace(rec.Runtime) == "" {
		return AppSkillCursor{}, false
	}
	key := rec.ID + "\x00" + rec.Runtime
	if cur, ok := s.appSkillCursors.Load(key); ok && cur.SHA256 != "" {
		return cur, true
	}
	if cur, ok := rec.AppSkillCursors[rec.Runtime]; ok && cur.SHA256 != "" {
		return cur, true
	}
	if s.store != nil {
		if meta, exists := s.store.Meta(rec.ID); exists {
			if cur, ok := meta.AppSkillCursors[rec.Runtime]; ok && cur.SHA256 != "" {
				return cur, true
			}
		}
	}
	return AppSkillCursor{}, false
}

func (s *Service) recordAppSkillCursor(sessionID, runtime string, parsed parsedAppSkillBlock) {
	if s == nil || parsed.SkillSHA256 == "" {
		return
	}
	sid := strings.TrimSpace(sessionID)
	rt := strings.TrimSpace(runtime)
	if sid == "" || rt == "" {
		return
	}
	cur := AppSkillCursor{
		AppID:     parsed.AppID,
		Version:   parsed.Version,
		SHA256:    parsed.SkillSHA256,
		UpdatedAt: time.Now().UnixMilli(),
	}
	key := sid + "\x00" + rt
	s.appSkillCursors.Store(key, cur)
	if s.store != nil {
		if meta, exists := s.store.Meta(sid); exists {
			prev := meta.AppSkillCursors[rt]
			if prev.AppID != cur.AppID || prev.Version != cur.Version || prev.SHA256 != cur.SHA256 {
				_, _, _ = s.store.UpdateMetadata(sid, func(sm *SessionMetadata) {
					if sm.AppSkillCursors == nil {
						sm.AppSkillCursors = make(map[string]AppSkillCursor, 1)
					}
					sm.AppSkillCursors[rt] = cur
				})
			}
		}
	}
}

// InvalidateAppSkillCursor clears the session's injected app skill cursor
// across all runtimes (e.g., after context compaction) so the very next turn
// injects the full <primary_skill> block once again.
func (s *Service) InvalidateAppSkillCursor(sessionID string) {
	if s == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	deletePrefixedKeys(&s.appSkillCursors, []string{sid + "\x00"})
	if s.store != nil {
		if meta, exists := s.store.Meta(sid); exists && len(meta.AppSkillCursors) > 0 {
			_, _, _ = s.store.UpdateMetadata(sid, func(sm *SessionMetadata) {
				sm.AppSkillCursors = nil
			})
		}
	}
}

func (s *Service) clearAppSkillCursorForRuntime(sessionID, runtime string) {
	if s == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	rt := strings.TrimSpace(runtime)
	if sid == "" || rt == "" {
		return
	}
	s.appSkillCursors.Delete(sid + "\x00" + rt)
	if s.store != nil {
		if meta, exists := s.store.Meta(sid); exists {
			if _, ok := meta.AppSkillCursors[rt]; ok {
				_, _, _ = s.store.UpdateMetadata(sid, func(sm *SessionMetadata) {
					delete(sm.AppSkillCursors, rt)
					if len(sm.AppSkillCursors) == 0 {
						sm.AppSkillCursors = nil
					}
				})
			}
		}
	}
}

// deduplicateAppSkillInUserPrompt replaces a repeated <hoxi_work_app> /
// <primary_skill> block embedded in a user prompt with a compact single-line
// header when the same (appId, version, sha256) was already injected in this
// session. New sessions, subagents, version/content changes, and post-compaction
// turns always receive the full <primary_skill> body.
func (s *Service) deduplicateAppSkillInUserPrompt(
	rec SessionRecord,
	promptText string,
) (outText string, parsed parsedAppSkillBlock, found bool, deduplicated bool) {
	parsed, found = parseAppSkillBlock(promptText)
	if !found {
		return promptText, parsedAppSkillBlock{}, false, false
	}
	if rec.Subagent || rec.ContextPending {
		return promptText, parsed, true, false
	}
	cur, hasCur := s.lookupAppSkillCursor(rec)
	if !hasCur || !appSkillCursorMatches(cur, parsed) {
		return promptText, parsed, true, false
	}
	replacement := formatWorkAppInjectedWithDynamic(parsed.AppID, parsed.Version, parsed.DynamicRemainder)
	out := promptText[:parsed.FullStart] + replacement + promptText[parsed.FullEnd:]
	return out, parsed, true, true
}

func replaceFirstTextDeliveryPart(parts []MessagePart, oldSub, newSub string) []MessagePart {
	if oldSub == "" || oldSub == newSub || len(parts) == 0 {
		return parts
	}
	out := append([]MessagePart(nil), parts...)
	for i := range out {
		if out[i].Type == "text" && strings.Contains(out[i].Text, oldSub) {
			out[i].Text = strings.Replace(out[i].Text, oldSub, newSub, 1)
			break
		}
	}
	return out
}
