import { reconcile, unwrap } from "solid-js/store";
import { applyManagedStatusSnapshot } from "../store/session-status-sync";
import {
  clearSessionPendingSteer,
  isMessagePendingSteer,
  recallPendingSteer,
  removeSessionTurnByID,
  setSessionPendingSteer,
} from "../store/session-steer";
import { removeSessionFromStore } from "../store/session-lifecycle";
import { setWorkspace, workspace } from "../store/workspace-state";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

describe("session pending steer and recall", () => {
  it("recalls a pending steer into the composer even when message.removed SSE arrives before HTTP 200", async () => {
    const saved = structuredClone(unwrap(workspace));
    const savedFetch = globalThis.fetch;
    const calls: Array<{ url: string; body?: string }> = [];
    const sid = "ses_steer_recall_ok";
    const msgID = "msg_u_steer_1";

    globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      calls.push({ url, body: typeof init?.body === "string" ? init.body : undefined });
      // Simulate server SSE `message.removed` arriving BEFORE the HTTP response returns.
      removeSessionTurnByID(sid, msgID);
      return {
        ok: true,
        status: 200,
        json: async () => ({
          ok: true,
          recalled: true,
          messageID: msgID,
          pendingMessageIDs: ["msg_u_steer_2"],
        }),
      } as Response;
    }) as typeof fetch;

    try {
      setWorkspace("sessions", [
        {
          id: sid,
          title: "Steer Recall",
          directory: "/project/steer",
          runtime: "native",
          managed: true,
          time: { created: 1, updated: 1 },
        },
      ]);
      setWorkspace("statusBySession", sid, { type: "busy" });
      setWorkspace("messagesBySession", sid, [
        {
          info: { id: "msg_u_init", sessionID: sid, role: "user", time: { created: 1 } },
          parts: [{ id: "p_0", sessionID: sid, messageID: "msg_u_init", type: "text", text: "Initial prompt" }],
        },
        {
          info: { id: msgID, sessionID: sid, role: "user", time: { created: 2 } },
          parts: [
            {
              id: "p_1",
              sessionID: sid,
              messageID: msgID,
              type: "text",
              text: "Pivot to fix tests first",
              metadata: {
                hoxiSkill: { key: "skl_demo", name: "demo-skill", status: "requested" },
              },
            },
            {
              id: "p_2",
              sessionID: sid,
              messageID: msgID,
              type: "file",
              mime: "image/png",
              filename: "shot.png",
              url: "data:image/png;base64,AA==",
            },
          ],
        },
      ]);
      setSessionPendingSteer(sid, [msgID, "msg_u_steer_2"]);
      assertTrue(isMessagePendingSteer(sid, msgID));

      const outcome = await recallPendingSteer(sid, msgID);
      assertEqual(outcome.recalled, true);
      assertEqual(outcome.alreadyConsumed, undefined);
      assertEqual(isMessagePendingSteer(sid, msgID), false);
      assertEqual(isMessagePendingSteer(sid, "msg_u_steer_2"), true);
      assertEqual(workspace.messagesBySession[sid].length, 1);
      assertEqual(workspace.messagesBySession[sid][0].info.id, "msg_u_init");

      const draft = workspace.composerDraftEditBySession[sid];
      assertTrue(Boolean(draft), "recalled steer must populate composerDraftEditBySession");
      assertEqual(draft!.id, `recall_${msgID}`);
      assertEqual(draft!.text, "Pivot to fix tests first");
      assertEqual(draft!.attachments?.length, 1);
      assertEqual(draft!.attachments?.[0]?.filename, "shot.png");
      assertDeepEqual(draft!.skillSelection, { key: "skl_demo", name: "demo-skill" });
      assertEqual(calls.length, 1);
      assertTrue(calls[0].url.includes(`/api/hoxi/sessions/${sid}/recall-steer?directory=%2Fproject%2Fsteer`));
      assertEqual(calls[0].body, JSON.stringify({ messageID: msgID }));
    } finally {
      globalThis.fetch = savedFetch;
      setWorkspace(reconcile(saved));
    }
  });

  it("handles 409 steer_already_consumed by clearing badge while keeping turn and composer intact", async () => {
    const saved = structuredClone(unwrap(workspace));
    const savedFetch = globalThis.fetch;
    const sid = "ses_steer_recall_409";
    const msgID = "msg_u_steer_consumed";

    globalThis.fetch = (async () =>
      ({
        ok: false,
        status: 409,
        text: async () =>
          JSON.stringify({
            error: "steer message has already been consumed or is no longer pending",
            code: "steer_already_consumed",
            messageID: msgID,
            pendingMessageIDs: [],
          }),
      }) as Response) as typeof fetch;

    try {
      setWorkspace("sessions", [
        {
          id: sid,
          title: "Steer 409",
          directory: "/project/steer",
          runtime: "native",
          managed: true,
          time: { created: 1, updated: 1 },
        },
      ]);
      setWorkspace("statusBySession", sid, { type: "busy" });
      setWorkspace("messagesBySession", sid, [
        {
          info: { id: msgID, sessionID: sid, role: "user", time: { created: 2 } },
          parts: [{ id: "p_1", sessionID: sid, messageID: msgID, type: "text", text: "Already running steer" }],
        },
      ]);
      setSessionPendingSteer(sid, [msgID]);

      const outcome = await recallPendingSteer(sid, msgID);
      assertEqual(outcome.recalled, false);
      assertEqual(outcome.alreadyConsumed, true);
      assertEqual(isMessagePendingSteer(sid, msgID), false);
      assertEqual(workspace.messagesBySession[sid].length, 1, "consumed steer bubble must remain intact");
      assertEqual(workspace.composerDraftEditBySession[sid], undefined, "composer must not be overwritten on 409");
    } finally {
      globalThis.fetch = savedFetch;
      setWorkspace(reconcile(saved));
    }
  });

  it("syncs pendingSteer from hoxi.status.snapshot and cleans up on idle or session deletion", () => {
    const saved = structuredClone(unwrap(workspace));
    const sid = "ses_steer_snapshot";
    try {
      setWorkspace("sessions", [
        {
          id: sid,
          title: "Snapshot Sync",
          directory: "/project/snap",
          runtime: "native",
          managed: true,
          time: { created: 1, updated: 1 },
        },
      ]);
      setWorkspace("sessionIndex", sid, { managed: true, updated: 1 });

      applyManagedStatusSnapshot([sid], {}, { [sid]: ["msg_u_s1"] });
      assertTrue(isMessagePendingSteer(sid, "msg_u_s1"));

      // Omitting from pendingSteer clears managed session pending badges even while still busy.
      applyManagedStatusSnapshot([sid], {}, {});
      assertEqual(isMessagePendingSteer(sid, "msg_u_s1"), false);

      // Re-populate and verify session deletion purges pendingSteerBySession cleanly.
      setSessionPendingSteer(sid, ["msg_u_s2"]);
      assertTrue(isMessagePendingSteer(sid, "msg_u_s2"));
      removeSessionFromStore(sid);
      assertEqual(workspace.pendingSteerBySession[sid], undefined);

      clearSessionPendingSteer(sid);
      assertEqual(workspace.pendingSteerBySession[sid], undefined);
    } finally {
      setWorkspace(reconcile(saved));
    }
  });
});
