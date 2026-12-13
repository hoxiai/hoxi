// web/src/__tests__/session-stream.test.ts
import {
  clearTurnDispatchState,
  isSessionTurnRetrying,
  rememberTurnDispatch,
} from "../store/auto-failover";
import {
  forgetSessionTelemetry,
  recordPromptDispatched,
} from "../store/provider-telemetry";
import {
  applyPartDeltaBatch,
  applyStreamFrameBatch,
  upsertMessageInfo,
  upsertMessagePart,
} from "../store/session-stream";
import { mergeServerTurnsInto } from "../store/message-lookup";
import { setWorkspace, workspace } from "../store/workspace";
import { assertDeepEqual, assertEqual, describe, it } from "./test-harness";

describe("session stream first-token and retry attribution", () => {
  it("ignores user prompt echoes in InitialEvents frame batches until real assistant output arrives", () => {
    const origNow = Date.now;
    let fakeNow = 2_000_000;
    Date.now = () => fakeNow;
    const sessionID = "ses_ttft_batch";
    const prov = "ttft_batch_prov";
    try {
      setWorkspace("providerTelemetry", prov, undefined as any);
      setWorkspace("messagesBySession", sessionID, []);
      rememberTurnDispatch(sessionID, {
        poolID: "pool_1",
        target: { providerID: prov, modelID: "gpt-6.2-sol" },
        promptText: "hello",
        triedKeys: new Set([`${prov}/gpt-6.2-sol`]),
        sameModelRetries: 0,
        backendRetried: false,
        retrying: true,
        dispatchedAt: fakeNow,
      });
      recordPromptDispatched(sessionID, prov, "gpt-6.2-sol");

      // 400ms after submit, backend broadcasts InitialEvents (user info + user part + empty assistant info)
      // in one frame batch. This MUST NOT record TTFT or clear retrying state.
      fakeNow += 400;
      applyStreamFrameBatch({
        infos: [
          {
            id: "msg_u_2000400_1",
            sessionID,
            role: "user",
            time: { created: fakeNow },
          },
          {
            id: "msg_a_2000400_2",
            sessionID,
            role: "assistant",
            providerID: prov,
            modelID: "gpt-6.2-sol",
            time: { created: fakeNow },
          },
        ],
        parts: [
          {
            id: "prt_u_1",
            sessionID,
            messageID: "msg_u_2000400_1",
            type: "text",
            text: "hello",
          },
        ],
        deltas: [],
      });

      assertDeepEqual(workspace.providerTelemetry[prov]?.ttftSamplesMs ?? [], []);
      assertEqual(isSessionTurnRetrying(sessionID), true);

      // A discarded reasoning part must also be ignored.
      fakeNow += 600;
      applyStreamFrameBatch({
        infos: [],
        parts: [
          {
            id: "prt_r_discard",
            sessionID,
            messageID: "msg_a_2000400_2",
            type: "reasoning",
            text: "",
            time: { start: fakeNow },
            metadata: { discarded: true },
          },
        ],
        deltas: [],
      });
      assertDeepEqual(workspace.providerTelemetry[prov]?.ttftSamplesMs ?? [], []);
      assertEqual(isSessionTurnRetrying(sessionID), true);

      // Real assistant output arrives at 15,000ms after dispatch.
      fakeNow = 2_015_000;
      applyStreamFrameBatch({
        infos: [],
        parts: [
          {
            id: "prt_a_1",
            sessionID,
            messageID: "msg_a_2000400_2",
            type: "text",
            text: "Hi",
          },
        ],
        deltas: [],
      });

      assertDeepEqual(workspace.providerTelemetry[prov]?.ttftSamplesMs ?? [], [15_000]);
      assertDeepEqual(
        workspace.providerTelemetry[prov]?.models?.["gpt-6.2-sol"]?.ttftSamplesMs ?? [],
        [15_000]
      );
      assertEqual(isSessionTurnRetrying(sessionID), false);
    } finally {
      Date.now = origNow;
      forgetSessionTelemetry([sessionID]);
      clearTurnDispatchState(sessionID);
      setWorkspace("messagesBySession", sessionID, undefined as any);
      setWorkspace("providerTelemetry", prov, undefined as any);
    }
  });

  it("ignores sequential user part/delta updates and out-of-order msg_u_ parts before recording assistant TTFT", () => {
    const origNow = Date.now;
    let fakeNow = 3_000_000;
    Date.now = () => fakeNow;
    const sessionID = "ses_ttft_seq";
    const prov = "ttft_seq_prov";
    try {
      setWorkspace("providerTelemetry", prov, undefined as any);
      setWorkspace("messagesBySession", sessionID, []);
      recordPromptDispatched(sessionID, prov, "gpt-6.2-sol");

      // Out-of-order user part arriving before message.updated (identified by msg_u_ prefix).
      fakeNow += 200;
      upsertMessagePart({
        id: "prt_u_early",
        sessionID,
        messageID: "msg_u_3000200_1",
        type: "text",
        text: "early echo",
      });
      assertDeepEqual(workspace.providerTelemetry[prov]?.ttftSamplesMs ?? [], []);

      // OpenCode-style opaque user message ID registered via message.updated, then part + delta.
      fakeNow += 300;
      upsertMessageInfo({
        id: "msg_opaque_user",
        sessionID,
        role: "user",
        time: { created: fakeNow },
      });
      upsertMessagePart({
        id: "prt_u_opaque",
        sessionID,
        messageID: "msg_opaque_user",
        type: "text",
        text: "prompt",
      });
      applyPartDeltaBatch([
        {
          sessionID,
          messageID: "msg_opaque_user",
          partID: "prt_u_opaque",
          field: "text",
          delta: " more",
        },
      ]);
      assertDeepEqual(workspace.providerTelemetry[prov]?.ttftSamplesMs ?? [], []);

      // Assistant delta arriving 8,500ms after dispatch records the real TTFT.
      fakeNow = 3_008_500;
      upsertMessageInfo({
        id: "msg_opaque_asst",
        sessionID,
        role: "assistant",
        providerID: prov,
        modelID: "gpt-6.2-sol",
        time: { created: fakeNow },
      });
      applyPartDeltaBatch([
        {
          sessionID,
          messageID: "msg_opaque_asst",
          partID: "prt_a_1",
          field: "text",
          delta: "Hello",
        },
      ]);
      assertDeepEqual(workspace.providerTelemetry[prov]?.ttftSamplesMs ?? [], [8_500]);
    } finally {
      Date.now = origNow;
      forgetSessionTelemetry([sessionID]);
      setWorkspace("messagesBySession", sessionID, undefined as any);
      setWorkspace("providerTelemetry", prov, undefined as any);
    }
  });

  it("keeps live running shell output when a REST snapshot arrives with empty running metadata", () => {
    const sessionID = "ses_running_shell_merge";
    const turns: any[] = [
      {
        info: { id: "msg_a_1", sessionID, role: "assistant", time: { created: 1000 } },
        parts: [
          {
            id: "prt_shell_1",
            sessionID,
            messageID: "msg_a_1",
            type: "tool",
            callID: "call_1",
            tool: "bash",
            state: {
              status: "running",
              input: { command: "go test ./..." },
              metadata: { output: "=== RUN TestA\n--- PASS: TestA" },
              time: { start: 1001 },
            },
          },
        ],
      },
    ];

    mergeServerTurnsInto(turns, [
      {
        info: { id: "msg_a_1", sessionID, role: "assistant", time: { created: 1000 } },
        parts: [
          {
            id: "prt_shell_1",
            sessionID,
            messageID: "msg_a_1",
            type: "tool",
            callID: "call_1",
            tool: "bash",
            state: {
              status: "running",
              input: { command: "go test ./..." },
              metadata: {},
              time: { start: 1001 },
            },
          },
        ],
      },
    ]);
    assertEqual(turns[0].parts[0].state.metadata?.output, "=== RUN TestA\n--- PASS: TestA");

    // Once completed, the authoritative completed snapshot replaces running state.
    mergeServerTurnsInto(turns, [
      {
        info: { id: "msg_a_1", sessionID, role: "assistant", time: { created: 1000, completed: 2000 } },
        parts: [
          {
            id: "prt_shell_1",
            sessionID,
            messageID: "msg_a_1",
            type: "tool",
            callID: "call_1",
            tool: "bash",
            state: {
              status: "completed",
              input: { command: "go test ./..." },
              output: "PASS\n",
              title: "go test ./...",
              metadata: {},
              time: { start: 1001, end: 1990 },
            },
          },
        ],
      },
    ]);
    assertEqual(turns[0].parts[0].state.status, "completed");
    assertEqual(turns[0].parts[0].state.output, "PASS\n");
  });
});
