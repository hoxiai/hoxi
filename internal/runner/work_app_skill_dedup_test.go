package runner

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkAppPrimarySkillDedupLifecycleCompactionRestartAndSubagent(t *testing.T) {
	storeDir := filepath.Join(t.TempDir(), "sessions")
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, storeDir)
	t.Cleanup(svc.CloseAll)

	rec := SessionRecord{
		ID:           "ses_workapp_1",
		Runtime:      string(RuntimeAntigravity),
		ProjectDir:   ws,
		WorktreePath: ws,
		SandboxMode:  "local",
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}

	skillV1 := strings.Repeat("1688 运营专家核心指令与合规规则。", 120)
	skillV2 := skillV1 + "\n新增：支持竞品 12 域批量采集。"

	buildBlock := func(version, dynamic, skill string) string {
		var b strings.Builder
		b.WriteString(`<hoxi_work_app id="1688" version="` + version + `">` + "\n")
		if dynamic != "" {
			b.WriteString(dynamic + "\n")
		}
		b.WriteString("<primary_skill>\n" + skill + "\n</primary_skill>\n")
		b.WriteString("</hoxi_work_app>")
		return b.String()
	}

	block1 := buildBlock("1.10.2", "activeStore: store-A\npendingDrafts: 3", skillV1)
	full1 := buildTurnSystemPrompt(rec, block1)

	// Turn 1 (first activation, ExternalID == ""): injects full <primary_skill>.
	got1 := svc.nativeCLISystemForTurn(rec, block1, full1)
	if !strings.Contains(got1, skillV1) || !strings.Contains(got1, "<primary_skill>") {
		t.Fatalf("Turn 1 must inject full primary_skill, got len=%d", len(got1))
	}
	svc.recordCLISystemDeliveredForTurn(rec, block1)
	if _, _, err := svc.store.UpdateMetadata(rec.ID, func(sm *SessionMetadata) {
		sm.ExternalID = "agy_conv_1"
	}); err != nil {
		t.Fatal(err)
	}
	svc.store.FlushSession(rec.ID)

	// Turn 2 (unchanged skill + unchanged dynamic): emits ONLY compact single-line header!
	loaded, _ := svc.store.Get(rec.ID)
	got2 := svc.nativeCLISystemForTurn(loaded, block1, buildTurnSystemPrompt(loaded, block1))
	wantHeader := `<hoxi_work_app active="1688" version="1.10.2" skillInjected="true" />`
	if got2 != wantHeader {
		t.Fatalf("Turn 2 unchanged must emit lightweight header %q, got %q", wantHeader, got2)
	}
	if strings.Contains(got2, "<primary_skill>") || strings.Contains(got2, skillV1) {
		t.Fatal("Turn 2 must not repeat primary_skill body")
	}

	// Turn 3 (dynamic store state changed, skill UNCHANGED): emits dynamic update + skillInjected="true" WITHOUT repeating primary_skill!
	block3 := buildBlock("1.10.2", "activeStore: store-B\npendingDrafts: 7", skillV1)
	got3 := svc.nativeCLISystemForTurn(loaded, block3, buildTurnSystemPrompt(loaded, block3))
	if strings.Contains(got3, "<primary_skill>") || strings.Contains(got3, skillV1) {
		t.Fatalf("Turn 3 dynamic change must NOT re-inject primary_skill body, got:\n%s", got3)
	}
	if !strings.Contains(got3, `skillInjected="true"`) || !strings.Contains(got3, "activeStore: store-B") {
		t.Fatalf("Turn 3 must keep updated dynamic lines and skillInjected header, got:\n%s", got3)
	}
	svc.recordCLISystemDeliveredForTurn(loaded, block3)

	// Simulate process restart: cursor must survive on disk so Turn 4 still deduplicates!
	svc.store.FlushSession(rec.ID)
	restarted := NewService(ws, nil, nil, storeDir)
	t.Cleanup(restarted.CloseAll)
	reloaded, ok := restarted.store.Get(rec.ID)
	if !ok {
		t.Fatal("session missing after restart")
	}
	got4 := restarted.nativeCLISystemForTurn(reloaded, block3, buildTurnSystemPrompt(reloaded, block3))
	if got4 != wantHeader {
		t.Fatalf("after restart unchanged skill must stay deduplicated (%q), got %q", wantHeader, got4)
	}

	// Turn 5 (version bump OR skill content change): MUST re-inject full <primary_skill>!
	block5 := buildBlock("1.10.3", "activeStore: store-B\npendingDrafts: 7", skillV2)
	got5 := restarted.nativeCLISystemForTurn(reloaded, block5, buildTurnSystemPrompt(reloaded, block5))
	if !strings.Contains(got5, skillV2) || !strings.Contains(got5, "<primary_skill>") {
		t.Fatalf("version/content change must re-inject full primary_skill, got:\n%s", got5)
	}
	restarted.recordCLISystemDeliveredForTurn(reloaded, block5)
	reloaded, _ = restarted.store.Get(rec.ID)

	// Turn 6 (same v1.10.3 again): deduplicated to lightweight header with new version!
	got6 := restarted.nativeCLISystemForTurn(reloaded, block5, buildTurnSystemPrompt(reloaded, block5))
	if got6 != `<hoxi_work_app active="1688" version="1.10.3" skillInjected="true" />` {
		t.Fatalf("expected updated lightweight header for v1.10.3, got %q", got6)
	}

	// Compaction invalidates cursor -> next turn MUST re-inject full <primary_skill>!
	restarted.InvalidateAppSkillCursor(rec.ID)
	reloaded, _ = restarted.store.Get(rec.ID)
	gotAfterCompact := restarted.nativeCLISystemForTurn(reloaded, block5, buildTurnSystemPrompt(reloaded, block5))
	if !strings.Contains(gotAfterCompact, skillV2) || !strings.Contains(gotAfterCompact, "<primary_skill>") {
		t.Fatalf("after compaction must re-inject full primary_skill, got:\n%s", gotAfterCompact)
	}

	// New session & subagent MUST always receive full initial context!
	newRec := SessionRecord{ID: "ses_brand_new", Runtime: string(RuntimeAntigravity), ProjectDir: ws, WorktreePath: ws}
	if gotNew := restarted.nativeCLISystemForTurn(newRec, block5, buildTurnSystemPrompt(newRec, block5)); !strings.Contains(gotNew, skillV2) {
		t.Fatalf("new session must receive full primary_skill")
	}
	subRec := SessionRecord{ID: "ses_sub_1", ParentID: rec.ID, Subagent: true, Runtime: string(RuntimeAntigravity), ExternalID: "sub_ext", ProjectDir: ws, WorktreePath: ws}
	if gotSub := restarted.nativeCLISystemForTurn(subRec, block5, buildTurnSystemPrompt(subRec, block5)); !strings.Contains(gotSub, skillV2) {
		t.Fatalf("subagent session must always receive full initial context")
	}
}

func TestWorkAppPrimarySkillUserPromptDedupAcrossTurnsAndCompaction(t *testing.T) {
	storeDir := filepath.Join(t.TempDir(), "sessions")
	ws := t.TempDir()
	svc := NewService(ws, nil, nil, storeDir)
	t.Cleanup(svc.CloseAll)

	rec := SessionRecord{ID: "ses_native_user_dedup", Runtime: string(RuntimeNative), ProjectDir: ws, WorktreePath: ws}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}

	skillText := strings.Repeat("店铺合规与运营规范。", 80)
	userTurn := "<hoxi_work_app active=\"1688\" version=\"1.10.2\">\n<primary_skill>\n" + skillText + "\n</primary_skill>\n</hoxi_work_app>\n\n帮我巡检 12 个域"

	// Turn 1: no cursor yet -> keeps full primary_skill.
	out1, parsed1, found1, dedup1 := svc.deduplicateAppSkillInUserPrompt(rec, userTurn)
	if !found1 || dedup1 || !strings.Contains(out1, skillText) {
		t.Fatalf("Turn 1 must keep full primary_skill: found=%v dedup=%v", found1, dedup1)
	}
	svc.recordAppSkillCursor(rec.ID, rec.Runtime, parsed1)

	// Turn 2: same skill -> collapses to single-line header while keeping user request intact!
	out2, _, found2, dedup2 := svc.deduplicateAppSkillInUserPrompt(rec, userTurn)
	if !found2 || !dedup2 {
		t.Fatalf("Turn 2 must deduplicate: found=%v dedup=%v", found2, dedup2)
	}
	if strings.Contains(out2, skillText) || !strings.Contains(out2, `<hoxi_work_app active="1688" version="1.10.2" skillInjected="true" />`) || !strings.Contains(out2, "帮我巡检 12 个域") {
		t.Fatalf("unexpected Turn 2 deduplicated prompt:\n%s", out2)
	}

	// Each identity dimension independently invalidates a previous injection.
	for _, changed := range []string{
		strings.Replace(userTurn, "1.10.2", "1.11.0", 1),
		strings.Replace(userTurn, skillText, skillText+" Updated", 1),
		strings.Replace(userTurn, "1688", "other", 1),
	} {
		if got, _, found, dedup := svc.deduplicateAppSkillInUserPrompt(rec, changed); !found || dedup || got != changed {
			t.Fatalf("app/version/body changes must each invalidate dedup: found=%v dedup=%v", found, dedup)
		}
	}

	// After compaction: cursor invalidated -> Turn 3 injects full primary_skill again!
	svc.InvalidateAppSkillCursor(rec.ID)
	out3, _, _, dedup3 := svc.deduplicateAppSkillInUserPrompt(rec, userTurn)
	if dedup3 || !strings.Contains(out3, skillText) {
		t.Fatalf("Turn 3 after compaction must re-inject full primary_skill: dedup=%v", dedup3)
	}

	// Host-rendered format ("Active Work App: <Display Name> (ID: 1688)" + <primary_skill name="1688-ops">)
	// must extract appId="1688" cleanly and deduplicate on subsequent turns.
	hostRendered := "<hoxi_work_app>\nActive Work App: 1688 商家工作台 (ID: 1688)\nAttached MCP Servers: work-local-1688\n<primary_skill name=\"1688-ops\">\n" + skillText + "\n</primary_skill>\nExecution Rule: Use MCP tools.\n</hoxi_work_app>"
	parsedHost, okHost := parseAppSkillBlock(hostRendered)
	if !okHost || parsedHost.AppID != "1688" {
		t.Fatalf("expected parenthetical (ID: 1688) extracted from host format, got ok=%v parsed=%+v", okHost, parsedHost)
	}
}
