import { describe, it, assertDeepEqual, assertEqual, assertTrue } from "./test-harness";
import { t } from "../i18n";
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

  it("supports pinning an HTTP model, flags CLI sessions, and refuses silent fallback when disconnected", () => {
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
          id: "deepseek",
          name: "DeepSeek",
          models: { "deepseek-chat": { id: "deepseek-chat", name: "DeepSeek Chat" } },
        },
        {
          id: "openai",
          name: "OpenAI",
          models: { "gpt-4.1": { id: "gpt-4.1", name: "GPT-4.1" } },
        },
      ] as any);
      setWorkspace("connectedProviders", ["antigravity", "deepseek", "openai"]);
      setWorkspace("aiBySession", sid, {
        model: { providerID: "antigravity", modelID: "gemini-4-neon-xhigh" },
      });

      const cliState = resolveSideChatModelState(sid);
      assertEqual(cliState.mode, "follow-session");
      assertEqual(cliState.supported, false);
      assertEqual(cliState.issue, "cli-runtime");
      assertEqual(cliState.sessionModelSupported, false);

      setSideChatModel("deepseek/deepseek-chat");
      assertEqual(sideChatModelChoiceKey(), "deepseek/deepseek-chat");
      const pinnedState = resolveSideChatModelState(sid);
      assertEqual(pinnedState.mode, "pinned");
      assertEqual(pinnedState.supported, true);
      assertEqual(pinnedState.sessionModelSupported, false);
      assertDeepEqual(resolveSideChatModel(sid), {
        providerID: "deepseek",
        modelID: "deepseek-chat",
      });

      // Disconnecting the pinned provider while another HTTP provider remains connected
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

      // Disconnecting every HTTP provider reports "no-http-providers".
      setWorkspace("connectedProviders", ["antigravity"]);
      const noHTTPState = resolveSideChatModelState(sid);
      assertEqual(noHTTPState.mode, "pinned");
      assertEqual(noHTTPState.supported, false);
      assertEqual(noHTTPState.issue, "no-http-providers");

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

  it("retries a failed entry with the newly chosen model without clearing an unrelated composer quote", async () => {
    const sid = "ses_side_retry_1";
    clearSessionSideChat(sid);
    try {
      const ok1 = await submitSideChatQuestion(sid, "Explain auth check", {
        quote: "if (!token) return 401;",
        providerID: "antigravity",
        modelID: "gemini-4-neon-xhigh",
        askFn: async () => {
          throw new Error("selected model is not an HTTP-configured provider");
        },
      });
      assertEqual(ok1, false);
      const failed = sideChatEntriesFor(sid)[0];
      assertEqual(failed.status, "error");

      openSideChat("new unrelated quote");
      let retriedPayload: any;
      const ok2 = await retrySideChatEntry(sid, failed.id, {
        providerID: "deepseek",
        modelID: "deepseek-chat",
        askFn: async (_id, _dir, payload) => {
          retriedPayload = payload;
          return {
            answer: "Returns 401 when auth header is missing.",
            providerID: "deepseek",
            modelID: "deepseek-chat",
            durationMs: 85,
            snapshot: { tier: 1, turnsIncluded: 1, totalTurns: 1, bytes: 512 },
          };
        },
      });
      assertTrue(ok2, "retry should succeed");
      assertEqual(retriedPayload?.providerID, "deepseek");
      assertEqual(retriedPayload?.modelID, "deepseek-chat");
      assertEqual(retriedPayload?.quote, "if (!token) return 401;");
      assertEqual(sideChatQuote(), "new unrelated quote");
      assertEqual(sideChatEntriesFor(sid).length, 1);
      assertEqual(sideChatEntriesFor(sid)[0].status, "answered");
      assertEqual(sideChatEntriesFor(sid)[0].modelID, "deepseek-chat");
    } finally {
      closeSideChat();
      clearSessionSideChat(sid);
    }
  });
});
