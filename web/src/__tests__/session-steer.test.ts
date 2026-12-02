import { reconcile, unwrap } from "solid-js/store";
import { applyManagedStatusSnapshot, syncSessionStatuses } from "../store/session-status-sync";
import {
  clearSessionPendingSteer,
  isMessagePendingSteer,
  recallPendingSteer,
  removeSessionTurnByID,
  restoreUndeliveredSteerDraft,
  setSessionPendingSteer,
} from "../store/session-steer";
import { removeSessionFromStore } from "../store/session-lifecycle";
import { setWorkspace, workspace } from "../store/workspace-state";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

describe("session pending steer and recall", () => {
  it("copies only undelivered steering back to the composer without removing the transcript", () => {
    const saved = structuredClone(unwrap(workspace));
    const sid = "ses_steer_undelivered";
    const mid = "msg_u_steer_failed";
    try {
      setWorkspace("messagesBySession", sid, [{
        info: { id: mid, sessionID: sid, role: "user", time: { created: 1 }, steerDelivery: "consumed" },
        parts: [
          { id: "p_text", sessionID: sid, messageID: mid, type: "text", text: "Fix tests first" },
          { id: "p_file", sessionID: sid, messageID: mid, type: "file", mime: "image/png", filename: "failure.png", url: "data:image/png;base64,AA==" },
        ],
      }]);
      restoreUndeliveredSteerDraft(sid, mid);
      assertEqual(workspace.composerDraftEditBySession[sid], undefined);
      setWorkspace("composerDraftEditBySession", sid, { id: "existing", text: "existing draft" });
      setWorkspace("messagesBySession", sid, 0, "info", "steerDelivery", "not_delivered");
      restoreUndeliveredSteerDraft(sid, mid);
      const draft = workspace.composerDraftEditBySession[sid];
      assertEqual(draft?.text, "existing draft\nFix tests first");
      assertEqual(draft?.attachments?.[0]?.filename, "failure.png");
      assertEqual(workspace.messagesBySession[sid][0].info.id, mid);
    } finally {
      setWorkspace(reconcile(saved));
    }
  });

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

      // Omitting from pendingSteer clears pending badges even when sessionIndex lacks managed metadata.
      const unindexedSid = "ses_steer_unindexed";
      setSessionPendingSteer(unindexedSid, ["msg_u_s_unindexed"]);
      applyManagedStatusSnapshot([sid], {}, {});
      assertEqual(isMessagePendingSteer(unindexedSid, "msg_u_s_unindexed"), false);
      assertEqual(workspace.pendingSteerBySession[unindexedSid], undefined);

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

  it("does not resurrect drained steers or wipe newly-pushed steers when recall HTTP arrives after SSE", async () => {
    const saved = structuredClone(unwrap(workspace));
    const savedFetch = globalThis.fetch;
    const sid = "ses_steer_http_sse_race";

    try {
      setWorkspace("sessions", [
        {
          id: sid,
          title: "HTTP vs SSE Race",
          directory: "/project/race",
          runtime: "native",
          managed: true,
          time: { created: 1, updated: 1 },
        },
      ]);
      setWorkspace("statusBySession", sid, { type: "busy" });
      setWorkspace("messagesBySession", sid, [
        {
          info: { id: "msg_u_s1", sessionID: sid, role: "user", time: { created: 1 } },
          parts: [{ id: "p_1", sessionID: sid, messageID: "msg_u_s1", type: "text", text: "first steer" }],
        },
        {
          info: { id: "msg_u_s2", sessionID: sid, role: "user", time: { created: 2 } },
          parts: [{ id: "p_2", sessionID: sid, messageID: "msg_u_s2", type: "text", text: "second steer" }],
        },
      ]);
      setSessionPendingSteer(sid, ["msg_u_s1", "msg_u_s2"]);

      // Case 1: While recall(S1) HTTP is in flight, SSE clears S2 (drained).
      // Stale HTTP 200 carrying pendingMessageIDs: ["msg_u_s2"] must NOT resurrect S2.
      globalThis.fetch = (async () => {
        setSessionPendingSteer(sid, []);
        return {
          ok: true,
          status: 200,
          json: async () => ({
            ok: true,
            recalled: true,
            messageID: "msg_u_s1",
            pendingMessageIDs: ["msg_u_s2"],
          }),
        } as Response;
      }) as typeof fetch;

      const out1 = await recallPendingSteer(sid, "msg_u_s1");
      assertEqual(out1.recalled, true);
      assertEqual(isMessagePendingSteer(sid, "msg_u_s1"), false);
      assertEqual(isMessagePendingSteer(sid, "msg_u_s2"), false, "stale HTTP must not resurrect drained S2");

      // Case 2: While recall(S2) HTTP is in flight, user pushes S3 and SSE delivers [S3].
      // Stale HTTP 200 carrying pendingMessageIDs: [] must NOT wipe out S3.
      setSessionPendingSteer(sid, ["msg_u_s2"]);
      globalThis.fetch = (async () => {
        setSessionPendingSteer(sid, ["msg_u_s3"]);
        return {
          ok: true,
          status: 200,
          json: async () => ({
            ok: true,
            recalled: true,
            messageID: "msg_u_s2",
            pendingMessageIDs: [],
          }),
        } as Response;
      }) as typeof fetch;

      const out2 = await recallPendingSteer(sid, "msg_u_s2");
      assertEqual(out2.recalled, true);
      assertEqual(isMessagePendingSteer(sid, "msg_u_s2"), false);
      assertEqual(isMessagePendingSteer(sid, "msg_u_s3"), true, "stale HTTP must not wipe newly-pushed S3");
    } finally {
      globalThis.fetch = savedFetch;
      setWorkspace(reconcile(saved));
    }
  });

  it("merges back-to-back recalled steers into composerDraftEditBySession without losing the first", async () => {
    const saved = structuredClone(unwrap(workspace));
    const savedFetch = globalThis.fetch;
    const sid = "ses_steer_merge_recalls";

    globalThis.fetch = (async (_input: RequestInfo | URL, init?: RequestInit) => {
      const parsed = JSON.parse(String(init?.body || "{}")) as { messageID?: string };
      return {
        ok: true,
        status: 200,
        json: async () => ({
          ok: true,
          recalled: true,
          messageID: parsed.messageID,
          pendingMessageIDs: [],
        }),
      } as Response;
    }) as typeof fetch;

    try {
      setWorkspace("sessions", [
        {
          id: sid,
          title: "Merge Recalls",
          directory: "/project/merge",
          runtime: "native",
          managed: true,
          time: { created: 1, updated: 1 },
        },
      ]);
      setWorkspace("statusBySession", sid, { type: "busy" });
      setWorkspace("messagesBySession", sid, [
        {
          info: { id: "msg_u_r1", sessionID: sid, role: "user", time: { created: 1 } },
          parts: [
            {
              id: "p_1",
              sessionID: sid,
              messageID: "msg_u_r1",
              type: "text",
              text: "First steer note",
              metadata: { hoxiSkill: { key: "skl_first", name: "first-skill", status: "requested" } },
            },
            {
              id: "p_2",
              sessionID: sid,
              messageID: "msg_u_r1",
              type: "file",
              mime: "image/png",
              filename: "one.png",
              url: "data:image/png;base64,AA==",
            },
          ],
        },
        {
          info: { id: "msg_u_r2", sessionID: sid, role: "user", time: { created: 2 } },
          parts: [
            { id: "p_3", sessionID: sid, messageID: "msg_u_r2", type: "text", text: "Second steer note" },
            {
              id: "p_4",
              sessionID: sid,
              messageID: "msg_u_r2",
              type: "file",
              mime: "image/png",
              filename: "two.png",
              url: "data:image/png;base64,BB==",
            },
          ],
        },
      ]);
      setSessionPendingSteer(sid, ["msg_u_r1", "msg_u_r2"]);

      // Recall both back-to-back before the composer consumes the first draft edit.
      const [out1, out2] = await Promise.all([
        recallPendingSteer(sid, "msg_u_r1"),
        recallPendingSteer(sid, "msg_u_r2"),
      ]);
      assertEqual(out1.recalled, true);
      assertEqual(out2.recalled, true);

      const draft = workspace.composerDraftEditBySession[sid];
      assertTrue(Boolean(draft), "merged draft must exist");
      assertEqual(draft!.text, "First steer note\nSecond steer note");
      assertEqual(draft!.attachments?.length, 2);
      assertEqual(draft!.attachments?.[0]?.filename, "one.png");
      assertEqual(draft!.attachments?.[1]?.filename, "two.png");
      assertDeepEqual(draft!.skillSelection, { key: "skl_first", name: "first-skill" });
    } finally {
      globalThis.fetch = savedFetch;
      setWorkspace(reconcile(saved));
    }
  });

  it("does not write a recalled draft when the session is deleted while recall is in flight", async () => {
    const saved = structuredClone(unwrap(workspace));
    const savedFetch = globalThis.fetch;
    const sid = "ses_steer_deleted_mid_recall";
    const msgID = "msg_u_del_1";

    globalThis.fetch = (async () => {
      // Simulate user deleting the session before the recall HTTP response returns.
      removeSessionFromStore(sid);
      return {
        ok: true,
        status: 200,
        json: async () => ({
          ok: true,
          recalled: true,
          messageID: msgID,
          pendingMessageIDs: [],
        }),
      } as Response;
    }) as typeof fetch;

    try {
      setWorkspace("sessions", [
        {
          id: sid,
          title: "To Delete",
          directory: "/tmp/proj",
          runtime: "native",
          managed: true,
          time: { created: 1, updated: 1 },
        },
      ]);
      setWorkspace("statusBySession", sid, { type: "busy" });
      setWorkspace("messagesBySession", sid, [
        {
          info: { id: msgID, sessionID: sid, role: "user", time: { created: 1 } },
          parts: [{ id: "p_del_1", sessionID: sid, messageID: msgID, type: "text", text: "Ghost draft" }],
        },
      ]);
      setSessionPendingSteer(sid, [msgID]);

      const result = await recallPendingSteer(sid, msgID);
      assertEqual(result.recalled, false);
      assertEqual(workspace.composerDraftEditBySession[sid], undefined);
      assertEqual(workspace.pendingSteerBySession[sid], undefined);
    } finally {
      globalThis.fetch = savedFetch;
      setWorkspace(reconcile(saved));
    }
  });

  it("ignores deleted sessions and trims/dedupes IDs in pending steer updates and snapshots", () => {
    const saved = structuredClone(unwrap(workspace));
    const deletedSID = "ses_steer_deleted_guard";
    const liveSID = "ses_steer_norm_guard";

    try {
      setWorkspace("sessions", [
        {
          id: deletedSID,
          title: "Deleted",
          directory: "/tmp/proj",
          runtime: "native",
          managed: true,
          time: { created: 1, updated: 1 },
        },
        {
          id: liveSID,
          title: "Live",
          directory: "/tmp/proj",
          runtime: "native",
          managed: true,
          time: { created: 1, updated: 1 },
        },
      ]);
      removeSessionFromStore(deletedSID);

      setSessionPendingSteer(deletedSID, ["msg_u_ghost"]);
      assertEqual(workspace.pendingSteerBySession[deletedSID], undefined);

      applyManagedStatusSnapshot(
        [liveSID],
        {},
        {
          [deletedSID]: ["msg_u_ghost"],
          [liveSID]: ["  msg_u_1 ", "msg_u_1", "", "msg_u_2"],
        }
      );
      assertEqual(workspace.pendingSteerBySession[deletedSID], undefined);
      assertDeepEqual(workspace.pendingSteerBySession[liveSID], ["msg_u_1", "msg_u_2"]);
    } finally {
      setWorkspace(reconcile(saved));
    }
  });

  it("clears pendingSteerBySession when syncSessionStatuses observes a session become idle", async () => {
    const saved = structuredClone(unwrap(workspace));
    const savedFetch = globalThis.fetch;
    const sid = "ses_steer_sync_idle";

    globalThis.fetch = (async () => ({
      ok: true,
      status: 200,
      json: async () => ({
        [sid]: { type: "idle" },
      }),
    }) as Response) as typeof fetch;

    try {
      setWorkspace("rootDir", "/tmp/proj");
      setWorkspace("sessions", [
        {
          id: sid,
          title: "Sync Idle",
          directory: "/tmp/proj",
          runtime: "native",
          managed: true,
          time: { created: 1, updated: 1 },
        },
      ]);
      setWorkspace("statusBySession", sid, { type: "busy" });
      setSessionPendingSteer(sid, ["msg_u_stale"]);
      assertEqual(isMessagePendingSteer(sid, "msg_u_stale"), true);

      await syncSessionStatuses("/tmp/proj");
      assertEqual(workspace.statusBySession[sid]?.type, "idle");
      assertEqual(workspace.pendingSteerBySession[sid], undefined);
    } finally {
      globalThis.fetch = savedFetch;
      setWorkspace(reconcile(saved));
    }
  });
});
