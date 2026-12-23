import { describe, it, assertDeepEqual, assertEqual, assertTrue } from "./test-harness";
import {
  createIMECompositionGuard,
  IME_POST_COMPOSITION_GUARD_MS,
} from "../components/timeline/composer-keyboard";
import { t } from "../i18n";
import {
  getInternalLLMProviderModelGroups,
  getSideChatProviderModelGroups,
} from "../store/provider-catalog";
import { submitSessionPrompt } from "../store/session-goal";
import {
  cancelSideChat,
  clearSessionSideChat,
  closeSideChat,
  isSideChatBusy,
  openSideChat,
  resolveSideChatModel,
  resolveSideChatModelState,
  retrySideChatEntry,
  setSideChatModel,
  sideChatEntriesFor,
  sideChatModelChoiceKey,
  sideChatOpen,
  sideChatQuote,
  submitSideChatQuestion,
} from "../store/side-chat";
import { setWorkspace, workspace } from "../store/workspace-state";

describe("side-chat store", () => {
  it("accepts a bare /btw while busy but never consumes an undeliverable question", async () => {
    const sid = "ses_side_busy";
    const previous = workspace.activeSessionID;
    let release!: () => void;
    const gate = new Promise<void>((resolve) => { release = resolve; });
    let accepted = 0;
    const submit = (text: string) => submitSessionPrompt(text, null, {
      directory: "/side-chat", onLocalCommandAccepted: () => { accepted++; },
    });
    try {
      setWorkspace("activeSessionID", null);
      assertEqual(await submit("/btw hello").catch((e: Error) => e.message), t("timeline.sideChatNeedsSession"));
      setWorkspace("activeSessionID", sid);
      const first = submitSideChatQuestion(sid, "first", {
        askFn: async () => {
          await gate;
          return { answer: "Done", providerID: "probe", modelID: "mini", durationMs: 1,
            snapshot: { tier: 1, turnsIncluded: 1, totalTurns: 1, bytes: 1 } };
        },
      });
      assertEqual(await submit("/btw second").catch((e: Error) => e.message), t("timeline.sideChatBusy"));
      assertEqual(accepted, 0);
      await submit("/btw");
      release();
      assertTrue(await first);
      assertEqual(accepted, 1);
      assertTrue(sideChatOpen());
      assertDeepEqual(sideChatEntriesFor(sid).map((entry) => entry.question), ["first"]);
    } finally {
      release();
      closeSideChat();
      clearSessionSideChat(sid);
      setWorkspace("activeSessionID", previous);
    }
  });

  it("submits read-only questions, carries prior Q&A history, and clears cleanly", async () => {
    const sid = "ses_side_unit_1";
    clearSessionSideChat(sid);
    openSideChat("selected code snippet");
    assertTrue(sideChatOpen(), "drawer should open");
    assertEqual(sideChatQuote(), "selected code snippet");

    let seenHistoryLen = -1;
    let seenQuote = "";
    const ok1 = await submitSideChatQuestion(sid, "Why no cache?", {
      askFn: async (_id, _dir, payload) => {
        seenHistoryLen = payload.history?.length ?? 0;
        seenQuote = payload.quote ?? "";
        return {
          answer: "To prevent stale auth state.",
          providerID: "openai",
          modelID: "gpt-4o",
          durationMs: 120,
          snapshot: { tier: 1, turnsIncluded: 2, totalTurns: 2, bytes: 1024 },
        };
      },
    });
    assertTrue(ok1, "first side-chat ask should succeed");
    assertEqual(seenHistoryLen, 0);
    assertEqual(seenQuote, "selected code snippet");
    assertEqual(sideChatQuote(), null);
    assertEqual(sideChatEntriesFor(sid).length, 1);
    assertEqual(sideChatEntriesFor(sid)[0].status, "answered");

    let secondHistoryLen = -1;
    const ok2 = await submitSideChatQuestion(sid, "Any tradeoff?", {
      askFn: async (_id, _dir, payload) => {
        secondHistoryLen = payload.history?.length ?? 0;
        return {
          answer: "Slightly more DB reads.",
          providerID: "openai",
          modelID: "gpt-4o",
          durationMs: 90,
          snapshot: { tier: 1, turnsIncluded: 2, totalTurns: 2, bytes: 1024 },
        };
      },
    });
    assertTrue(ok2, "second side-chat ask should succeed");
    assertEqual(secondHistoryLen, 1);
    assertEqual(sideChatEntriesFor(sid).length, 2);

    clearSessionSideChat(sid);
    assertEqual(sideChatEntriesFor(sid).length, 0);
    closeSideChat();
  });

  it("discards stale responses after cancel or session cleanup", async () => {
    const sid = "ses_side_unit_2";
    clearSessionSideChat(sid);

    let resolvePending: ((v: any) => void) | undefined;
    const pendingPromise = submitSideChatQuestion(sid, "Will be canceled", {
      askFn: () =>
        new Promise((resolve) => {
          resolvePending = resolve;
        }),
    });
    assertTrue(isSideChatBusy(sid), "should be busy while in flight");
    cancelSideChat(sid);
    assertTrue(!isSideChatBusy(sid), "should clear busy after cancel");
    resolvePending?.({
      answer: "Stale answer",
      providerID: "openai",
      modelID: "gpt-4o",
      durationMs: 50,
      snapshot: { tier: 1, turnsIncluded: 1, totalTurns: 1, bytes: 200 },
    });
    const ok = await pendingPromise;
    assertTrue(!ok, "canceled request must ignore late resolution");
    assertEqual(sideChatEntriesFor(sid)[0].status, "error");
    clearSessionSideChat(sid);
  });

  it("resolves session model first and falls back to workspace default model", () => {
    const sid = "ses_side_model_1";
    const prevDefault = workspace.defaultAI.model;
    const prevSessionAI = workspace.aiBySession[sid];
    try {
      setWorkspace("defaultAI", "model", { providerID: "openai", modelID: "gpt-4.1" });
      setWorkspace("aiBySession", sid, undefined as any);
      assertDeepEqual(resolveSideChatModel(sid), { providerID: "openai", modelID: "gpt-4.1" });

      setWorkspace("aiBySession", sid, {
        model: { providerID: "anthropic", modelID: "claude-sonnet-4" },
      });
      assertDeepEqual(resolveSideChatModel(sid), {
        providerID: "anthropic",
        modelID: "claude-sonnet-4",
      });

      setWorkspace("aiBySession", sid, undefined as any);
      setWorkspace("defaultAI", "model", null as any);
      assertEqual(resolveSideChatModel(sid), undefined);
    } finally {
      setSideChatModel(null);
      setWorkspace("defaultAI", "model", prevDefault);
      setWorkspace("aiBySession", sid, prevSessionAI as any);
    }
  });

  it("supports both local CLI and HTTP models, includes CLI in picker groups, and refuses silent fallback when disconnected", () => {
    const sid = "ses_side_model_picker";
    const prevProviders = workspace.providers;
    const prevConnected = workspace.connectedProviders;
    const prevSessionAI = workspace.aiBySession[sid];
    const prevDefault = workspace.defaultAI.model;
    try {
      setSideChatModel(null);
      setWorkspace("providers", [
        {
          id: "antigravity",
          name: "Antigravity",
          source: "runner",
          models: { "gemini-4-neon-xhigh": { id: "gemini-4-neon-xhigh", name: "Gemini Neon" } },
        },
        {
          id: "codex",
          name: "Codex",
          source: "runner",
          models: { "gpt-5.4": { id: "gpt-5.4", name: "GPT-5.4" } },
        },
        {
          id: "deepseek",
          name: "DeepSeek",
          models: { "deepseek-chat": { id: "deepseek-chat", name: "DeepSeek Chat" } },
        },
        {
          id: "openai",
          name: "OpenAI",
          models: {
            "gpt-4.1": { id: "gpt-4.1", name: "GPT-4.1" },
            "gpt-image-1": { id: "gpt-image-1", name: "GPT Image 1" },
          },
        },
      ] as any);
      setWorkspace("connectedProviders", ["antigravity", "codex", "deepseek", "openai"]);
      setWorkspace("aiBySession", sid, {
        model: { providerID: "antigravity", modelID: "gemini-4-neon-xhigh" },
      });

      // Side Chat picker groups include both local CLI and HTTP chat models (excluding utility models),
      // while internal background LLM groups remain strictly HTTP-only.
      const sideGroupIDs = getSideChatProviderModelGroups().map((g) => g.providerID);
      assertTrue(sideGroupIDs.includes("antigravity"), "side chat groups should include antigravity CLI");
      assertTrue(sideGroupIDs.includes("codex"), "side chat groups should include codex CLI");
      assertTrue(sideGroupIDs.includes("deepseek"), "side chat groups should include deepseek HTTP");
      const openAISideModels = getSideChatProviderModelGroups()
        .find((g) => g.providerID === "openai")
        ?.models.map((m) => m.id);
      assertDeepEqual(openAISideModels, ["gpt-4.1"]);
      const internalGroupIDs = getInternalLLMProviderModelGroups().map((g) => g.providerID);
      assertTrue(!internalGroupIDs.includes("antigravity"), "internal LLM groups must exclude CLI runtimes");

      // Local CLI main session is directly supported when following the session.
      const cliState = resolveSideChatModelState(sid);
      assertEqual(cliState.mode, "follow-session");
      assertEqual(cliState.supported, true);
      assertEqual(cliState.isLocalCLI, true);
      assertEqual(cliState.runtime, "antigravity");
      assertEqual(cliState.sessionModelSupported, true);
      assertDeepEqual(resolveSideChatModel(sid), {
        providerID: "antigravity",
        modelID: "gemini-4-neon-xhigh",
      });

      // Pinning a different local CLI model carries its runner runtime.
      setSideChatModel("codex/gpt-5.4");
      assertEqual(sideChatModelChoiceKey(), "codex/gpt-5.4");
      const pinnedCLIState = resolveSideChatModelState(sid);
      assertEqual(pinnedCLIState.mode, "pinned");
      assertEqual(pinnedCLIState.supported, true);
      assertEqual(pinnedCLIState.isLocalCLI, true);
      assertEqual(pinnedCLIState.runtime, "codex");

      // Pinning an HTTP model clears the CLI runtime override.
      setSideChatModel("deepseek/deepseek-chat");
      assertEqual(sideChatModelChoiceKey(), "deepseek/deepseek-chat");
      const pinnedState = resolveSideChatModelState(sid);
      assertEqual(pinnedState.mode, "pinned");
      assertEqual(pinnedState.supported, true);
      assertEqual(pinnedState.isLocalCLI, false);
      assertEqual(pinnedState.runtime, undefined);
      assertEqual(pinnedState.sessionModelSupported, true);
      assertDeepEqual(resolveSideChatModel(sid), {
        providerID: "deepseek",
        modelID: "deepseek-chat",
      });

      // Disconnecting the pinned provider while other providers remain connected
      // must surface "disconnected" and keep returning the explicit pinned target so
      // backend /side-chat rejects it rather than falling back to the session model.
      setWorkspace("connectedProviders", ["antigravity", "openai"]);
      const disconnectedState = resolveSideChatModelState(sid);
      assertEqual(disconnectedState.mode, "pinned");
      assertEqual(disconnectedState.supported, false);
      assertEqual(disconnectedState.issue, "disconnected");
      assertDeepEqual(resolveSideChatModel(sid), {
        providerID: "deepseek",
        modelID: "deepseek-chat",
      });

      // Disconnecting every provider (both HTTP and local CLI) reports "no-providers".
      setWorkspace("connectedProviders", []);
      const noProvidersState = resolveSideChatModelState(sid);
      assertEqual(noProvidersState.mode, "pinned");
      assertEqual(noProvidersState.supported, false);
      assertEqual(noProvidersState.issue, "no-providers");

      // Resetting back to follow-session restores empty key.
      setSideChatModel("");
      assertEqual(sideChatModelChoiceKey(), "");

      // Explicit session model: null must not silently inherit workspace.defaultAI.model.
      setWorkspace("connectedProviders", ["deepseek", "openai"]);
      setWorkspace("defaultAI", "model", { providerID: "openai", modelID: "gpt-4.1" });
      setWorkspace("aiBySession", sid, { model: null });
      const explicitNullState = resolveSideChatModelState(sid);
      assertEqual(explicitNullState.sessionModel, undefined);
      assertEqual(explicitNullState.supported, false);
      assertEqual(explicitNullState.issue, "no-model");
    } finally {
      setSideChatModel(null);
      setWorkspace("providers", prevProviders);
      setWorkspace("connectedProviders", prevConnected);
      setWorkspace("aiBySession", sid, prevSessionAI as any);
      setWorkspace("defaultAI", "model", prevDefault);
    }
  });

  it("retries a failed entry with the newly chosen model and runtime without clearing an unrelated composer quote", async () => {
    const sid = "ses_side_retry_1";
    clearSessionSideChat(sid);
    try {
      const ok1 = await submitSideChatQuestion(sid, "Explain auth check", {
        quote: "if (!token) return 401;",
        providerID: "antigravity",
        modelID: "gemini-4-neon-xhigh",
        runtime: "antigravity",
        askFn: async () => {
          throw new Error("temporary failure");
        },
      });
      assertEqual(ok1, false);
      const failed = sideChatEntriesFor(sid)[0];
      assertEqual(failed.status, "error");

      openSideChat("new unrelated quote");
      let retriedPayload: any;
      const ok2 = await retrySideChatEntry(sid, failed.id, {
        providerID: "codex",
        modelID: "gpt-5.4",
        runtime: "codex",
        askFn: async (_id, _dir, payload) => {
          retriedPayload = payload;
          return {
            answer: "Returns 401 when auth header is missing.",
            providerID: "codex",
            modelID: "gpt-5.4",
            durationMs: 85,
            snapshot: { tier: 1, turnsIncluded: 1, totalTurns: 1, bytes: 512 },
          };
        },
      });
      assertTrue(ok2, "retry should succeed");
      assertEqual(retriedPayload?.providerID, "codex");
      assertEqual(retriedPayload?.modelID, "gpt-5.4");
      assertEqual(retriedPayload?.runtime, "codex");
      assertEqual(retriedPayload?.quote, "if (!token) return 401;");
      assertEqual(sideChatQuote(), "new unrelated quote");
      assertEqual(sideChatEntriesFor(sid).length, 1);
      assertEqual(sideChatEntriesFor(sid)[0].status, "answered");
      assertEqual(sideChatEntriesFor(sid)[0].modelID, "gpt-5.4");
    } finally {
      closeSideChat();
      clearSessionSideChat(sid);
    }
  });

  it("guards IME pinyin candidate selection Enter/Escape against accidental Side Chat send or close", () => {
    let clock = 1000;
    const guard = createIMECompositionGuard(() => clock);
    const enter = { key: "Enter", keyCode: 13, isComposing: false };
    const esc = { key: "Escape", keyCode: 27, isComposing: false };

    assertEqual(guard.isIMEKeyEvent(enter), false);

    // Active IME composition blocks Enter and Escape
    guard.onCompositionStart();
    assertEqual(guard.isComposing(), true);
    assertEqual(guard.isIMEKeyEvent(enter), true);
    assertEqual(guard.isIMEKeyEvent(esc), true);

    // WebKit commit Enter with keyCode=229 or Process key is blocked even after compositionend
    guard.onCompositionEnd();
    assertEqual(guard.isComposing(), false);
    assertEqual(guard.isIMEKeyEvent({ key: "Enter", keyCode: 229, isComposing: false }), true);
    assertEqual(guard.isIMEKeyEvent({ key: "Process", keyCode: 229, isComposing: false }), true);

    // Immediate trailing Enter/Escape fired right after compositionend on macOS WKWebView is blocked
    clock += 10;
    assertEqual(guard.isIMEKeyEvent(enter), true);
    assertEqual(guard.isIMEKeyEvent(esc), true);
    assertEqual(guard.isIMEKeyEvent({ key: "a", keyCode: 65, isComposing: false }), false);

    // Ordinary Enter/Escape works once the brief post-composition window passes
    clock += IME_POST_COMPOSITION_GUARD_MS;
    assertEqual(guard.isIMEKeyEvent(enter), false);
    assertEqual(guard.isIMEKeyEvent(esc), false);

    // Reset clears both active composition and trailing window immediately
    guard.onCompositionStart();
    guard.onCompositionEnd();
    guard.reset();
    assertEqual(guard.isIMEKeyEvent(enter), false);
  });
});
