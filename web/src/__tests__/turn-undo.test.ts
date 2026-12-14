// web/src/__tests__/turn-undo.test.ts
import {
  closeTurnUndoModal,
  confirmTurnUndo,
  openTurnUndoPreview,
  turnUndoModal,
} from "../store/turn-undo";
import { assertDeepEqual, assertEqual, describe, it } from "./test-harness";

function makeJSONResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("surgical turn undo store & wire contract", () => {
  it("previews turn undo and applies with TOCTOU expectedDigests", async () => {
    const origFetch = globalThis.fetch;
    const calls: Array<{ url: string; method: string; body: unknown }> = [];
    try {
      globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        const method = (init?.method ?? "GET").toUpperCase();
        const body = init?.body ? JSON.parse(String(init.body)) : undefined;
        calls.push({ url, method, body });
        if (url === "/api/hoxi/sessions/ses_u1/turn-undo-preview") {
          return makeJSONResponse({
            sessionID: "ses_u1",
            messageID: "msg_a1",
            turnIndex: 1,
            canApply: true,
            files: [
              { path: "src/app.ts", action: "modify", additions: 1, deletions: 2, digest: "sha256_abc" },
            ],
            conflicts: [],
            expectedDigests: { "src/app.ts": "sha256_abc" },
          });
        }
        if (url === "/api/hoxi/sessions/ses_u1/turn-undo") {
          return makeJSONResponse({
            applied: true,
            sessionID: "ses_u1",
            messageID: "msg_a1",
            turnIndex: 1,
            files: [
              { path: "src/app.ts", action: "modify", additions: 1, deletions: 2, digest: "sha256_abc" },
            ],
          });
        }
        return makeJSONResponse([], 200);
      }) as typeof fetch;

      const preview = await openTurnUndoPreview("ses_u1", "msg_a1");
      assertEqual(preview?.canApply, true);
      assertEqual(turnUndoModal()?.preview?.turnIndex, 1);

      const applied = await confirmTurnUndo();
      assertEqual(applied?.applied, true);
      assertEqual(turnUndoModal()?.appliedCount, 1);

      const applyCall = calls.find((c) => c.url === "/api/hoxi/sessions/ses_u1/turn-undo");
      assertDeepEqual(applyCall?.body, {
        messageID: "msg_a1",
        expectedDigests: { "src/app.ts": "sha256_abc" },
      });
    } finally {
      closeTurnUndoModal();
      globalThis.fetch = origFetch;
    }
  });

  it("refuses confirmTurnUndo when preview reports conflicts", async () => {
    const origFetch = globalThis.fetch;
    let applyCalled = false;
    try {
      globalThis.fetch = (async (input: RequestInfo | URL) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url.endsWith("/turn-undo-preview")) {
          return makeJSONResponse({
            sessionID: "ses_u2",
            messageID: "msg_a2",
            turnIndex: 2,
            canApply: false,
            files: [],
            conflicts: [{ path: "main.go", code: "content_mismatch", reason: "overlapping edits" }],
            expectedDigests: {},
          });
        }
        applyCalled = true;
        return makeJSONResponse({ error: "should not be called" }, 500);
      }) as typeof fetch;

      await openTurnUndoPreview("ses_u2", "msg_a2");
      const res = await confirmTurnUndo();
      assertEqual(res, null);
      assertEqual(applyCalled, false);
    } finally {
      closeTurnUndoModal();
      globalThis.fetch = origFetch;
    }
  });
});
