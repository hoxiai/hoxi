// web/src/__tests__/subagent-config.test.ts
import { describe, it, assertDeepEqual, assertEqual } from "./test-harness";
import { dictionaries, locale, setLocale } from "../i18n";
import { hoxiAPI } from "../services/api";
import {
  listRootSubagentSessions,
  resolveSubagentSessionStatus,
  setWorkspace,
  workspace,
} from "../store/workspace";
import {
  buildDelegationTaskValue,
  canDelegateSubagentsInSession,
  displaySubagentDescription,
  effectiveAllowedSubagents,
  evalTaskPolicyDecision,
  extractUserTurnSubagent,
  forgetComposerSubagents,
  getComposerSubagent,
  getSubagentProviderModelGroups,
  isReservedAgentID,
  legacySubagentModel,
  listDelegatableSubagents,
  listSessionDelegatableSubagents,
  migrateRootlessComposerSubagent,
  readDelegationPolicy,
  readGlobalTaskPolicy,
  readSubagents,
  recommendEconomySubagentModel,
  refreshSubagentCatalog,
  resolveSessionDelegatedAgent,
  selectComposerSubagent,
  syncEngineSubagentsFromAgentList,
  transferDraftComposerSubagent,
} from "../store/subagent-config";
import {
  beginComposerDraftEdit,
  editQueuedPrompt,
  enqueueSessionPrompt,
  flushEditingQueuedPromptToQueue,
  forgetPromptQueueState,
} from "../store/prompt-queue";
import { parseSubtaskPlanBlock } from "../store/orchestration-parser";
import { buildMentionSuggestions } from "../components/timeline/composer-autocomplete";
import { resolveSubagentVisual } from "../components/timeline/SubagentAvatar";

const config = {
  permission: { task: "ask" },
  subagent_model: "legacy/model",
  agent: {
    general: { mode: "subagent", model: "p/general", steps: 5 },
    explore: { model: "p/explore" },
    scout: { mode: "subagent", disable: true },
    reviewer: {
      mode: "subagent",
      description: "reviews code",
      permission: { edit: "deny" },
      hidden: true,
    },
    build: { mode: "primary", permission: { task: { "*": "deny", reviewer: "allow" } } },
    plan: { mode: "primary", permission: { task: { "*": "deny" } } },
    compaction: { mode: "primary" },
  },
};

describe("subagent config", () => {
  it("offers isolated CLI and API models but never unisolated or utility choices", () => {
    const prev = workspace.providers;
    const connected = workspace.connectedProviders;
    try {
      const cliModel = "gemini-4-neon-xhigh";
      setWorkspace("providers", [
        { id: "antigravity", source: "runner", models: { [cliModel]: { id: cliModel } } },
        { id: "qoder", source: "runner", models: { "qoder-mini": { id: "qoder-mini" } } },
        { id: "api", source: "config", models: {
          "gpt-image-1": { id: "gpt-image-1" },
          "text-mini": { id: "text-mini", capabilities: { toolcall: false } },
          "gpt-5-mini": { id: "gpt-5-mini" },
        } },
      ] as never);
      setWorkspace("connectedProviders", ["antigravity", "qoder", "api"]);
      const ids = getSubagentProviderModelGroups().flatMap((group) => group.models.map((m) => m.fullKey));
      assertDeepEqual(ids.sort(), [`antigravity/${cliModel}`, "api/gpt-5-mini"]);
      assertEqual(recommendEconomySubagentModel("qoder"), "api/gpt-5-mini");
      const config = { agent: { review: { model: `antigravity/${cliModel}` } } };
      assertEqual(listDelegatableSubagents({ config, runtime: "native" }).some((s) => s.id === "review"), true);
      assertEqual(listDelegatableSubagents({ config, runtime: "opencode" }).some((s) => s.id === "review"), false);
    } finally {
      setWorkspace("providers", prev);
      setWorkspace("connectedProviders", connected);
    }
  });

  it("lists builtin and custom subagents without primary or hidden system agents", () => {
    const ids = readSubagents(config).map((entry) => entry.id);
    assertDeepEqual(ids, ["general", "explore", "scout", "review", "reviewer"]);
  });

  it("maps agent fields onto the roster entry", () => {
    const reviewer = readSubagents(config).find((entry) => entry.id === "reviewer");
    assertEqual(reviewer?.readOnly, true, "edit: deny is read-only");
    assertEqual(reviewer?.hidden, true);
    assertEqual(reviewer?.mode, "subagent");
    assertEqual(reviewer?.steps, 0, "unset steps means unlimited");
    const general = readSubagents(config).find((entry) => entry.id === "general");
    assertEqual(general?.steps, 5);
    assertEqual(general?.model, "p/general");
    const scout = readSubagents(config).find((entry) => entry.id === "scout");
    assertEqual(scout?.disabled, true);
  });

  it("reads the global task policy and the legacy subagent_model", () => {
    assertEqual(readGlobalTaskPolicy(config), "ask");
    assertEqual(readGlobalTaskPolicy({}), "inherit");
    assertEqual(legacySubagentModel(config), "legacy/model");
    assertEqual(legacySubagentModel({}), "");
  });

  it("distinguishes inherit, allow-all and allowlist delegation", () => {
    assertDeepEqual(readDelegationPolicy("build", config), {
      kind: "allowlist",
      allow: ["reviewer"],
    });
    assertDeepEqual(readDelegationPolicy("plan", config), { kind: "all", action: "deny" });
    assertDeepEqual(readDelegationPolicy("debug", config), { kind: "inherit" });
  });

  it("resolves which subagents a primary agent may invoke", () => {
    const ids = ["general", "explore", "scout", "review", "reviewer"];
    assertDeepEqual(effectiveAllowedSubagents("build", ids, config), ["reviewer"]);
    assertDeepEqual(effectiveAllowedSubagents("plan", ids, config), []);
    assertEqual(effectiveAllowedSubagents("debug", ids, config), null, "inherit allows all");
    const deniedGlobal = { ...config, permission: { task: "deny" } };
    assertDeepEqual(effectiveAllowedSubagents("debug", ids, deniedGlobal), []);
    assertDeepEqual(effectiveAllowedSubagents("build", ids, deniedGlobal), ["reviewer"]);
  });

  it("builds task values that drop stale allowlist grants", () => {
    assertEqual(buildDelegationTaskValue({ "*": "deny", old: "allow" }, { kind: "inherit" }), null);
    assertEqual(buildDelegationTaskValue(undefined, { kind: "all", action: "ask" }), "ask");
    assertDeepEqual(
      buildDelegationTaskValue({ "*": "deny", old: "allow", reviewer: "allow" }, {
        kind: "allowlist",
        allow: ["reviewer"],
      }),
      { "*": "deny", reviewer: "allow", old: null }
    );
  });

  it("blocks reserved primary, system and builtin agent ids from custom creation", () => {
    for (const id of ["build", "plan", "ask", "debug", "compaction", "title", "summary", "general", "explore", "scout", "review"]) {
      assertEqual(isReservedAgentID(id), true, `expected ${id} to be reserved`);
    }
    assertEqual(isReservedAgentID("reviewer"), false);
    assertEqual(isReservedAgentID("custom-reviewer"), false);
  });

  it("propagates engine readOnly metadata onto unconfigured builtin subagents", async () => {
    const origListAgents = hoxiAPI.listAgents;
    try {
      hoxiAPI.listAgents = async () => [
        { name: "review", mode: "subagent", description: "Read-only reviewer", readOnly: true, builtIn: true },
        { name: "general", mode: "subagent", description: "General subagent", readOnly: false, builtIn: true },
      ];
      await refreshSubagentCatalog();
      const reviewEntry = readSubagents({}).find((entry) => entry.id === "review");
      assertEqual(reviewEntry?.readOnly, true, "engine readOnly should propagate to builtin review");
      assertEqual(reviewEntry?.description, "Read-only reviewer");
      const generalEntry = readSubagents({}).find((entry) => entry.id === "general");
      assertEqual(generalEntry?.readOnly, false);
    } finally {
      hoxiAPI.listAgents = async () => [];
      await refreshSubagentCatalog();
      hoxiAPI.listAgents = origListAgents;
    }
  });

  it("excludes primary-only workspace agents from readSubagents when only model is configured", () => {
    const prevAgents = workspace.agents;
    try {
      setWorkspace("agents", [
        ...prevAgents,
        { name: "custom-primary-mode", mode: "primary", builtIn: true },
      ]);
      const list = readSubagents({
        agent: {
          "custom-primary-mode": { model: "anthropic/claude-sonnet-4-6" },
        },
      });
      assertEqual(
        list.some((item) => item.id === "custom-primary-mode"),
        false,
        "primary-only mode with model override must not leak into subagents"
      );
    } finally {
      setWorkspace("agents", prevAgents);
    }
  });

  it("filters delegatable subagents by runtime, disabled, hidden, policy, and plan readOnly", () => {
    // External CLI runtimes cannot delegate subagents.
    assertDeepEqual(
      listDelegatableSubagents({ runtime: "claude-code", config }),
      []
    );
    // In build mode with allowlist [reviewer], hidden reviewer is omitted by default
    // unless includeHidden is true.
    assertDeepEqual(
      listDelegatableSubagents({ primaryMode: "build", runtime: "native", config }).map((e) => e.id),
      []
    );
    assertDeepEqual(
      listDelegatableSubagents({
        primaryMode: "build",
        runtime: "native",
        includeHidden: true,
        config,
      }).map((e) => e.id),
      ["reviewer"]
    );
    // In debug mode (inherit policy), disabled scout & hidden reviewer are excluded.
    assertDeepEqual(
      listDelegatableSubagents({ primaryMode: "debug", runtime: "native", config }).map((e) => e.id),
      ["general", "explore", "review"]
    );
    // In plan mode with allow policy, returned subagents reflect readOnly: true.
    const planAllowed = listDelegatableSubagents({
      primaryMode: "plan",
      runtime: "native",
      config: { agent: { general: { mode: "subagent" } } },
    });
    const generalInPlan = planAllowed.find((e) => e.id === "general");
    assertEqual(generalInPlan?.readOnly, true, "plan mode subagents must display readOnly");
  });

  it("tracks source provenance (builtin, global, project) from engine list and config", () => {
    try {
      syncEngineSubagentsFromAgentList([
        { name: "review", mode: "subagent", builtIn: true, readOnly: true, description: "Builtin review" },
        { name: "project-sec", mode: "subagent", readOnly: true, model: "openai/gpt-5.4-mini", description: "Project sec" },
      ]);
      const list = readSubagents({
        agent: {
          "global-qa": { mode: "subagent", description: "Global QA" },
        },
      });
      assertEqual(list.find((e) => e.id === "review")?.source, "builtin");
      assertEqual(list.find((e) => e.id === "global-qa")?.source, "global");
      const proj = list.find((e) => e.id === "project-sec");
      assertEqual(proj?.source, "project");
      assertEqual(proj?.model, "openai/gpt-5.4-mini");
    } finally {
      syncEngineSubagentsFromAgentList([]);
    }
  });

  it("manages per-session Composer delegated subagent state with draft transfer and cleanup", () => {
    selectComposerSubagent(null, "@review", "/repo");
    assertEqual(getComposerSubagent(null, "/repo"), "review");
    transferDraftComposerSubagent("ses_del_1", "/repo");
    assertEqual(getComposerSubagent(null, "/repo"), null);
    assertEqual(getComposerSubagent("ses_del_1"), "review");
    forgetComposerSubagents(["ses_del_1"]);
    assertEqual(getComposerSubagent("ses_del_1"), null);
  });

  it("extracts user turn hoxiSubagent metadata and resolves session delegated agent", () => {
    const sub = extractUserTurnSubagent([
      {
        id: "prt_1",
        sessionID: "ses_1",
        messageID: "msg_1",
        type: "text",
        text: "Audit auth",
        metadata: { hoxiSubagent: { id: "review", readOnly: true, model: "openai/gpt-5.4-mini" } },
      } as any,
    ]);
    assertDeepEqual(sub, { id: "review", readOnly: true, model: "openai/gpt-5.4-mini" });

    const prevSessions = workspace.sessions;
    try {
      setWorkspace("sessions", [
        {
          id: "ses_child_rev",
          title: "Review diff",
          agent: "review",
          time: { created: 1, updated: 1 },
        },
      ]);
      assertEqual(resolveSessionDelegatedAgent("ses_child_rev"), "review");
    } finally {
      setWorkspace("sessions", prevSessions);
    }
  });

  it("groups @ mention suggestions as subagent -> context -> file and ranks exact ID first", () => {
    const items = buildMentionSuggestions({
      query: "rev",
      subagents: [
        {
          id: "code-reviewer",
          builtin: false,
          source: "global",
          description: "Reviews code",
          mode: "subagent",
          model: "",
          steps: 0,
          hidden: false,
          disabled: false,
          readOnly: true,
          prompt: "",
        },
        {
          id: "review",
          builtin: true,
          source: "builtin",
          description: "Read-only diff review",
          mode: "subagent",
          model: "",
          steps: 0,
          hidden: false,
          disabled: false,
          readOnly: true,
          prompt: "",
        },
      ],
      contextItems: [{ type: "context", label: "@changes", insertText: "@changes " }],
      files: ["src/review.ts"],
    });
    assertDeepEqual(
      items.map((i) => `${i.type}:${i.label}`),
      ["subagent:@review", "subagent:@code-reviewer", "context:@changes", "file:src/review.ts"]
    );
  });

  it("preserves and sanitizes optional per-task agent in parseSubtaskPlanBlock", () => {
    const parsed = parseSubtaskPlanBlock(
      JSON.stringify({
        title: "Parallel audit",
        concurrency: 2,
        tasks: [
          { id: "t1", title: "Audit", agent: "@review", prompt: "Audit auth" },
          { id: "t2", title: "Invalid", agent: "../bad", prompt: "Should drop bad agent" },
        ],
      })
    );
    assertEqual(parsed?.tasks[0].agent, "review");
    assertEqual(parsed?.tasks[1].agent, undefined);
  });

  it("evaluates wildcard and denylist permission.task maps consistently with backend", () => {
    const wildcardConfig = {
      permission: { task: { "*": "allow", "sec-*": "deny", "sec-review": "allow" } },
      agent: {
        "sec-audit": { mode: "subagent" },
        "sec-review": { mode: "subagent" },
        build: { mode: "primary", permission: { task: { "*": "allow", general: "deny" } } },
      },
    };
    assertEqual(evalTaskPolicyDecision("build", "general", wildcardConfig), "deny");
    assertEqual(evalTaskPolicyDecision("build", "review", wildcardConfig), "allow");
    assertEqual(evalTaskPolicyDecision("debug", "sec-audit", wildcardConfig), "deny");
    assertEqual(evalTaskPolicyDecision("debug", "sec-review", wildcardConfig), "allow");
    assertDeepEqual(
      effectiveAllowedSubagents("build", ["general", "explore", "review"], wildcardConfig),
      ["explore", "review"]
    );
    assertDeepEqual(
      effectiveAllowedSubagents("debug", ["sec-audit", "sec-review", "review"], wildcardConfig),
      ["sec-review", "review"]
    );
  });

  it("migrates rootless draft composer subagent when first workspace folder is chosen", () => {
    selectComposerSubagent(null, "review", null);
    assertEqual(getComposerSubagent(null, null), "review");
    migrateRootlessComposerSubagent("/workspace/first");
    assertEqual(getComposerSubagent(null, null), null);
    assertEqual(getComposerSubagent(null, "/workspace/first"), "review");
    selectComposerSubagent(null, null, "/workspace/first");
  });

  it("does not wedge queued-edit flush when text is cleared while a subagent chip remains", () => {
    const sid = "ses_queue_subagent_test";
    try {
      const queued = enqueueSessionPrompt(sid, "Original queued prompt", {
        subagent: "review",
      });
      editQueuedPrompt(sid, queued.id);
      const draftEdit = workspace.composerDraftEditBySession[sid]!;
      beginComposerDraftEdit(sid, draftEdit, {
        text: "",
        images: [],
        pastes: [],
        skillSelection: null,
        subagent: null,
      });
      const restored = flushEditingQueuedPromptToQueue(sid, {
        text: "   ",
        attachments: [],
        skillSelection: undefined,
        subagent: "review",
      });
      assertEqual(restored?.text, "Original queued prompt");
      assertEqual(restored?.subagent, "review");
      const after = workspace.queuedPromptsBySession[sid] ?? [];
      assertEqual(after.length, 1);
      assertEqual(after[0].text, "Original queued prompt");
      assertEqual(after[0].subagent, "review");
    } finally {
      forgetPromptQueueState([sid]);
    }
  });

  it("gates session subagent delegation on runtime, switched model target, and dedicated media models", () => {
    const prevSessions = workspace.sessions;
    const prevAI = { ...workspace.aiBySession };
    try {
      setWorkspace("sessions", [
        ...prevSessions,
        { id: "ses_agy_gate", title: "AGY", runtime: "antigravity", time: { created: 1, updated: 1 } },
        { id: "ses_claude_gate", title: "Claude", runtime: "claude-code", time: { created: 1, updated: 1 } },
        { id: "ses_native_gate", title: "Native", runtime: "native", time: { created: 1, updated: 1 } },
      ]);
      // External CLIs (agy, claude-code) never expose subagent delegation.
      assertEqual(canDelegateSubagentsInSession("ses_agy_gate"), false);
      assertDeepEqual(listSessionDelegatableSubagents("ses_agy_gate", { config: {} }), []);
      assertEqual(canDelegateSubagentsInSession("ses_claude_gate"), false);
      assertDeepEqual(listSessionDelegatableSubagents("ses_claude_gate", { config: {} }), []);

      // Native session with normal chat model supports delegation.
      setWorkspace("aiBySession", "ses_native_gate", {
        agent: "build",
        model: { providerID: "openai", modelID: "gpt-5.4" },
        effort: "",
        fastMode: false,
      });
      assertEqual(canDelegateSubagentsInSession("ses_native_gate"), true);
      assertEqual(
        listSessionDelegatableSubagents("ses_native_gate", { config: {} }).some((e) => e.id === "review"),
        true
      );

      // Switching the Composer model on a Native session to Antigravity immediately hides delegation.
      setWorkspace("aiBySession", "ses_native_gate", {
        agent: "build",
        model: { providerID: "antigravity", modelID: "gemini-3-pro" },
        effort: "",
        fastMode: false,
      });
      assertEqual(canDelegateSubagentsInSession("ses_native_gate"), false);
      assertDeepEqual(listSessionDelegatableSubagents("ses_native_gate", { config: {} }), []);

      // Selecting a dedicated image-generation model hides delegation on Native too.
      setWorkspace("aiBySession", "ses_native_gate", {
        agent: "build",
        model: { providerID: "openai", modelID: "gpt-image-1" },
        effort: "",
        fastMode: false,
      });
      assertEqual(canDelegateSubagentsInSession("ses_native_gate"), false);
      assertDeepEqual(listSessionDelegatableSubagents("ses_native_gate", { config: {} }), []);
    } finally {
      setWorkspace("sessions", prevSessions);
      setWorkspace("aiBySession", "ses_native_gate", prevAI["ses_native_gate"]);
    }
  });

  it("assigns distinct semantic avatars and stable fallback palettes per subagent role", () => {
    const explore = resolveSubagentVisual("@explore");
    const scout = resolveSubagentVisual("scout");
    const review = resolveSubagentVisual("review");
    const general = resolveSubagentVisual("general");
    const executor = resolveSubagentVisual("executor");
    assertEqual(explore.icon, "compass");
    assertEqual(explore.tone, "sky");
    assertEqual(scout.icon, "radar");
    assertEqual(scout.tone, "cyan");
    assertEqual(review.icon, "shield");
    assertEqual(review.tone, "amber");
    assertEqual(general.icon, "wrench");
    assertEqual(general.tone, "emerald");
    assertEqual(executor.icon, "terminal");
    assertEqual(executor.tone, "indigo");

    // Keyword-based semantic inference for project/global custom subagents.
    const secAudit = resolveSubagentVisual("sec-audit");
    assertEqual(secAudit.icon, "shield");
    assertEqual(secAudit.tone, "amber");
    const qaRunner = resolveSubagentVisual("qa-e2e");
    assertEqual(qaRunner.icon, "bug");
    assertEqual(qaRunner.tone, "rose");
    const dbMigrator = resolveSubagentVisual("db-migrator");
    assertEqual(dbMigrator.icon, "database");
    assertEqual(dbMigrator.tone, "teal");

    // Arbitrary custom names hash deterministically to a stable palette.
    const customA = resolveSubagentVisual("kestrel");
    const customB = resolveSubagentVisual("@KESTREL");
    assertEqual(customA.icon, "bot");
    assertEqual(customA.tone, customB.tone);
  });

  it("localizes untouched built-in subagent descriptions and preserves user overrides", () => {
    const prevLocale = locale();
    try {
      syncEngineSubagentsFromAgentList([
        {
          name: "review",
          mode: "subagent",
          builtIn: true,
          readOnly: true,
          description:
            "Cold-eyed read-only code review subagent for auditing diffs, concurrency races, security boundaries, and edge cases",
        },
      ]);

      // Untouched built-in follows the active UI locale.
      const untouched = readSubagents({}).find((entry) => entry.id === "review")!;
      assertEqual(untouched.descriptionCustomized, false);
      setLocale("zh-CN");
      assertEqual(
        displaySubagentDescription(untouched),
        dictionaries["zh-CN"].models.subagentBuiltinReviewDesc
      );
      setLocale("en-US");
      assertEqual(
        displaySubagentDescription(untouched),
        dictionaries["en-US"].models.subagentBuiltinReviewDesc
      );

      // User override in config is preserved verbatim across locale switches.
      const customized = readSubagents({
        agent: {
          review: { description: "Custom security diff reviewer" },
        },
      }).find((entry) => entry.id === "review")!;
      assertEqual(customized.descriptionCustomized, true);
      setLocale("zh-CN");
      assertEqual(displaySubagentDescription(customized), "Custom security diff reviewer");

      // Autocomplete surfaces localized built-in description when untouched.
      const suggestions = buildMentionSuggestions({
        query: "rev",
        subagents: [untouched],
        contextItems: [],
        files: [],
      });
      assertEqual(
        suggestions[0]?.detail,
        dictionaries["zh-CN"].models.subagentBuiltinReviewDesc
      );
    } finally {
      syncEngineSubagentsFromAgentList([]);
      setLocale(prevLocale);
    }
  });

  it("lists all non-archived descendants for a root conversation and resolves subagent statuses", () => {
    const prevSessions = workspace.sessions;
    const prevStatus = { ...workspace.statusBySession };
    const prevInterrupted = { ...workspace.interruptedBySession };
    const prevMessages = { ...workspace.messagesBySession };
    try {
      setWorkspace({
        sessions: [
          { id: "ses_hdr_root", title: "Main thread", directory: "/repo", time: { created: 10, updated: 10 } },
          { id: "ses_hdr_other", title: "Other thread", directory: "/repo", time: { created: 11, updated: 11 } },
          { id: "ses_hdr_c2", parentID: "ses_hdr_root", title: "Second", directory: "/repo", time: { created: 30, updated: 30 } },
          { id: "ses_hdr_c1", parentID: "ses_hdr_root", title: "First", directory: "/repo", time: { created: 20, updated: 20 } },
          { id: "ses_hdr_gc", parentID: "ses_hdr_c1", title: "Grandchild", directory: "/repo", time: { created: 40, updated: 40 } },
          { id: "ses_hdr_arch", parentID: "ses_hdr_root", title: "Archived", directory: "/repo", time: { created: 50, updated: 50, archived: 60 } },
        ],
        statusBySession: { ses_hdr_c1: { type: "busy" } },
        interruptedBySession: { ses_hdr_c2: "stopped" },
        messagesBySession: {
          ses_hdr_gc: [
            {
              info: {
                id: "msg_err",
                sessionID: "ses_hdr_gc",
                role: "assistant",
                error: { name: "Error", data: { message: "boom" } },
                time: { created: 41 },
              },
              parts: [],
            },
          ],
        },
      });

      // Empty conversation returns no subagents
      assertDeepEqual(listRootSubagentSessions("ses_hdr_other"), []);
      assertDeepEqual(listRootSubagentSessions(null), []);

      // Works identically whether called with the root session ID or a child/grandchild ID
      assertDeepEqual(
        listRootSubagentSessions("ses_hdr_root").map((s) => s.id),
        ["ses_hdr_c1", "ses_hdr_c2", "ses_hdr_gc"],
      );
      assertDeepEqual(
        listRootSubagentSessions("ses_hdr_gc").map((s) => s.id),
        ["ses_hdr_c1", "ses_hdr_c2", "ses_hdr_gc"],
      );

      // Status priority: approval > running > interrupted > error > completed
      assertEqual(resolveSubagentSessionStatus("ses_hdr_c1", new Set(["ses_hdr_c1"])), "approval");
      assertEqual(resolveSubagentSessionStatus("ses_hdr_c1", new Set()), "running");
      assertEqual(resolveSubagentSessionStatus("ses_hdr_c2", new Set()), "interrupted");
      assertEqual(resolveSubagentSessionStatus("ses_hdr_gc", new Set()), "error");
      assertEqual(resolveSubagentSessionStatus("ses_hdr_other", new Set()), "completed");
    } finally {
      setWorkspace({
        sessions: prevSessions,
        statusBySession: prevStatus,
        interruptedBySession: prevInterrupted,
        messagesBySession: prevMessages,
      });
    }
  });
});
