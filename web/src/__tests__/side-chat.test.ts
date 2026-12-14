import { describe, it, assertEqual, assertTrue } from "./test-harness";
import {
  cancelSideChat,
  clearSessionSideChat,
  closeSideChat,
  isSideChatBusy,
  openSideChat,
  sideChatEntriesFor,
  sideChatOpen,
  sideChatQuote,
  submitSideChatQuestion,
} from "../store/side-chat";

describe("side-chat store", () => {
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
});
