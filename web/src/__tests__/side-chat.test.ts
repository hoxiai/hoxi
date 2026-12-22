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
  sideChatEntriesFor,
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
      setWorkspace("defaultAI", "model", prevDefault);
      setWorkspace("aiBySession", sid, prevSessionAI as any);
    }
  });
});
