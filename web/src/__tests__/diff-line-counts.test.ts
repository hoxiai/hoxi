// web/src/__tests__/diff-line-counts.test.ts
import { createMemo, createRoot } from "solid-js";
import { isServer } from "solid-js/web";
import { countNetTextDiffLines } from "../components/timeline/diff-line-counts";
import {
  collectCycleChangedFiles,
  collectSessionChangedFiles,
} from "../components/timeline/tool-card-state";
import type { MessagePart } from "../services/sse-types";
import {
  collectSessionTouchedPaths,
  filterLocalSessionDiffsByTurns,
  setWorkspace,
  type MessageTurn,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, describe, it } from "./test-harness";

const sid = "ses_nat_diff_net";

function nativeEditPart(
  id: string,
  filePath: string,
  before: string,
  after: string,
  additions: number,
  deletions: number,
  tool: "edit" | "write" | "multiedit" = "edit"
): MessagePart {
  return {
    id,
    sessionID: sid,
    messageID: "msg_a",
    type: "tool",
    callID: id,
    tool,
    state: {
      status: "completed",
      input: { filePath },
      output: "ok",
      title: filePath,
      metadata: {
        filediff: { file: filePath, filePath, before, after, additions, deletions },
      },
      time: { start: 1, end: 2 },
    },
  } as MessagePart;
}

function nativePatchPart(
  id: string,
  files: Array<{
    relativePath: string;
    filePath: string;
    type: "add" | "update" | "delete" | "move";
    before: string;
    after: string;
    additions: number;
    deletions: number;
    movePath?: string;
  }>,
  patchInput = ""
): MessagePart {
  return {
    id,
    sessionID: sid,
    messageID: "msg_a",
    type: "tool",
    callID: id,
    tool: "apply_patch",
    state: {
      status: "completed",
      input: patchInput ? { patch: patchInput } : {},
      output: "ok",
      title: "apply_patch",
      metadata: { files },
      time: { start: 1, end: 2 },
    },
  } as MessagePart;
}

describe("countNetTextDiffLines", () => {
  it("computes exact line counts for disjoint hunks instead of inflating unchanged middle lines", () => {
    const before = Array.from({ length: 100 }, (_, i) => `line ${i + 1}`).join("\n") + "\n";
    const lines = before.trimEnd().split("\n");
    lines[1] = "line 2 edited";
    lines[98] = "line 99 edited";
    const after = lines.join("\n") + "\n";
    assertDeepEqual(countNetTextDiffLines(before, after), { additions: 2, deletions: 2 });
  });

  it("handles new files, full deletions, identical content, CRLF and distance bounds", () => {
    assertDeepEqual(countNetTextDiffLines("", "a\nb\n"), { additions: 2, deletions: 0 });
    assertDeepEqual(countNetTextDiffLines("a\nb\n", ""), { additions: 0, deletions: 2 });
    assertDeepEqual(countNetTextDiffLines("a\nb\n", "a\nb\n"), { additions: 0, deletions: 0 });
    assertDeepEqual(countNetTextDiffLines("a\r\nb\r\n", "a\nb\nc\n"), { additions: 1, deletions: 0 });
    assertEqual(countNetTextDiffLines("a\nb\nc\n", "x\ny\nz\n", 2), null);
  });

  it("counts EOF trailing newline changes and pure CRLF/LF conversions instead of +0 -0", () => {
    assertDeepEqual(countNetTextDiffLines("a\nb", "a\nb\n"), { additions: 1, deletions: 1 });
    assertDeepEqual(countNetTextDiffLines("a\nb\n", "a\nb"), { additions: 1, deletions: 1 });
    assertDeepEqual(countNetTextDiffLines("a\r\nb\r\n", "a\nb\n"), { additions: 2, deletions: 2 });
    assertDeepEqual(countNetTextDiffLines("a\r\nb\n", "a\nb\n"), { additions: 1, deletions: 1 });
    assertDeepEqual(countNetTextDiffLines("", "\n"), { additions: 1, deletions: 0 });
  });
});

describe("collectCycleChangedFiles net diff merging", () => {
  it("computes net additions/deletions across repeated contiguous edits instead of gross sum", () => {
    const b0 = "const a = 1;\nconst b = 2;\n";
    const b1 = "const a = 1;\nconst x = 10;\nconst y = 20;\nconst b = 2;\n";
    const b2 = "const a = 1;\nconst x = 11;\nconst z = 30;\nconst b = 2;\n";
    const turns: MessageTurn[] = [
      { info: { id: "msg_u1", sessionID: sid, role: "user", time: { created: 1 } }, parts: [] },
      {
        info: { id: "msg_a1", sessionID: sid, role: "assistant", time: { created: 2, completed: 3 } },
        parts: [
          nativeEditPart("e1", "src/app.ts", b0, b1, 2, 0),
          nativePatchPart("p2", [{
            relativePath: "src/app.ts",
            filePath: "src/app.ts",
            type: "update",
            before: b1,
            after: b2,
            additions: 2,
            deletions: 2,
          }]),
        ],
      },
    ];
    const changed = collectCycleChangedFiles(turns, sid);
    assertDeepEqual(
      changed.map((d) => ({ file: d.file, additions: d.additions, deletions: d.deletions })),
      [{ file: "src/app.ts", additions: 2, deletions: 0 }]
    );
    assertEqual(changed[0].before, b0);
    assertEqual(changed[0].after, b2);
  });

  it("drops a file when later edits in the cycle completely revert earlier edits, and tracks subsequent edits cleanly", () => {
    const b0 = "alpha\nbeta\n";
    const b1 = "alpha\ngamma\nbeta\n";
    const b2 = "alpha\nbeta\ndelta\n";
    const revertedOnly: MessageTurn[] = [
      {
        info: { id: "msg_a1", sessionID: sid, role: "assistant", time: { created: 2, completed: 3 } },
        parts: [
          nativeEditPart("e1", "src/rev.ts", b0, b1, 1, 0),
          nativeEditPart("e2", "src/rev.ts", b1, b0, 0, 1),
        ],
      },
    ];
    assertDeepEqual(collectCycleChangedFiles(revertedOnly, sid), []);

    const revertedThenEdited: MessageTurn[] = [
      {
        info: { id: "msg_a2", sessionID: sid, role: "assistant", time: { created: 4, completed: 5 } },
        parts: [
          nativeEditPart("e1", "src/rev.ts", b0, b1, 1, 0),
          nativeEditPart("e2", "src/rev.ts", b1, b0, 0, 1),
          nativeEditPart("e3", "src/rev.ts", b0, b2, 1, 0),
        ],
      },
    ];
    assertDeepEqual(
      collectCycleChangedFiles(revertedThenEdited, sid).map((d) => ({
        file: d.file, additions: d.additions, deletions: d.deletions,
      })),
      [{ file: "src/rev.ts", additions: 1, deletions: 0 }]
    );
  });

  it("does not absorb external concurrent edits when consecutive snapshots are non-contiguous", () => {
    const b0 = "line 1\n";
    const b1 = "line 1\nsessionA\n";
    const b1External = "line 1\nsessionA\nother1\nother2\nother3\nother4\n";
    const b2 = "line 1\nsessionA\nother1\nother2\nother3\nother4\nsessionA2\n";
    const turns: MessageTurn[] = [
      {
        info: { id: "msg_a1", sessionID: sid, role: "assistant", time: { created: 2, completed: 3 } },
        parts: [
          nativeEditPart("e1", "src/shared.ts", b0, b1, 1, 0),
          nativeEditPart("e2", "src/shared.ts", b1External, b2, 1, 0),
        ],
      },
    ];
    assertDeepEqual(
      collectCycleChangedFiles(turns, sid).map((d) => ({
        file: d.file, additions: d.additions, deletions: d.deletions,
      })),
      [{ file: "src/shared.ts", additions: 2, deletions: 0 }]
    );
  });

  it("resets counts on a new user turn while computing net diff across continueTask turns", () => {
    const b0 = "v0\n";
    const b1 = "v0\nv1\n";
    const b2 = "v0\nv2\n";
    const b3 = "v0\nv2\nv3\n";
    const turns: MessageTurn[] = [
      { info: { id: "msg_u1", sessionID: sid, role: "user", time: { created: 1 } }, parts: [] },
      {
        info: { id: "msg_a1", sessionID: sid, role: "assistant", time: { created: 2, completed: 3 } },
        parts: [nativeEditPart("e1", "src/flow.ts", b0, b1, 1, 0)],
      },
      { info: { id: "msg_u2", sessionID: sid, role: "user", continueTask: true, time: { created: 4 } }, parts: [] },
      {
        info: { id: "msg_a2", sessionID: sid, role: "assistant", time: { created: 5, completed: 6 } },
        parts: [nativeEditPart("e2", "src/flow.ts", b1, b2, 1, 1)],
      },
    ];
    assertDeepEqual(
      collectSessionChangedFiles(turns, sid).map((d) => ({
        file: d.file, additions: d.additions, deletions: d.deletions,
      })),
      [{ file: "src/flow.ts", additions: 1, deletions: 0 }]
    );

    const nextTaskTurns: MessageTurn[] = [
      ...turns,
      { info: { id: "msg_u3", sessionID: sid, role: "user", time: { created: 7 } }, parts: [] },
      {
        info: { id: "msg_a3", sessionID: sid, role: "assistant", time: { created: 8, completed: 9 } },
        parts: [nativeEditPart("e3", "src/flow.ts", b2, b3, 1, 0)],
      },
    ];
    assertDeepEqual(
      collectSessionChangedFiles(nextTaskTurns, sid).map((d) => ({
        file: d.file, additions: d.additions, deletions: d.deletions,
      })),
      [{ file: "src/flow.ts", additions: 1, deletions: 0 }]
    );
  });

  it("extracts native apply_patch input.patch, moves and unified headers in collectSessionTouchedPaths", () => {
    const patch = [
      "*** Begin Patch",
      "*** Update File: src/old.ts",
      "*** Move to: src/new.ts",
      "@@",
      "-a",
      "+b",
      "*** End Patch",
    ].join("\n");
    const unified = "--- a/src/uni.ts\n+++ b/src/uni.ts\n@@ -1,2 +1,2 @@\n---- not-a-file.md\n-old\n+new\n";
    const turns: MessageTurn[] = [
      {
        info: { id: "msg_a", sessionID: sid, role: "assistant", time: { created: 1, completed: 2 } },
        parts: [
          {
            id: "p_env", sessionID: sid, messageID: "msg_a", type: "tool", callID: "p_env", tool: "apply_patch",
            state: { status: "completed", input: { patch }, output: "", title: "", metadata: {}, time: { start: 1, end: 2 } },
          } as MessagePart,
          {
            id: "p_uni", sessionID: sid, messageID: "msg_a", type: "tool", callID: "p_uni", tool: "apply_patch",
            state: { status: "completed", input: { patch: unified }, output: "", title: "", metadata: {}, time: { start: 1, end: 2 } },
          } as MessagePart,
        ],
      },
    ];
    const touched = collectSessionTouchedPaths(sid, { [sid]: turns }, "/repo").sort();
    assertDeepEqual(touched, ["src/new.ts", "src/old.ts", "src/uni.ts"]);

    const moveThenEditTurns: MessageTurn[] = [
      {
        info: { id: "msg_m", sessionID: sid, role: "assistant", time: { created: 1, completed: 2 } },
        parts: [
          nativePatchPart("p_move", [{
            relativePath: "src/moved.ts",
            filePath: "src/orig.ts",
            movePath: "src/moved.ts",
            type: "move",
            before: "a\n",
            after: "a\nb\n",
            additions: 1,
            deletions: 0,
          }]),
          nativePatchPart("p_upd", [{
            relativePath: "src/moved.ts",
            filePath: "src/moved.ts",
            type: "update",
            before: "a\nb\n",
            after: "a\nb\nc\n",
            additions: 1,
            deletions: 0,
          }]),
        ],
      },
    ];
    const movedMerged = collectCycleChangedFiles(moveThenEditTurns, sid);
    assertEqual(movedMerged.length, 1);
    assertEqual(movedMerged[0].file, "src/moved.ts");
    assertEqual(movedMerged[0].movedFrom, "src/orig.ts");
    assertEqual(movedMerged[0].additions, 2);
    assertEqual(movedMerged[0].deletions, 0);

    const filtered = filterLocalSessionDiffsByTurns(
      sid,
      [
        { file: "src/new.ts", additions: 1, deletions: 1 },
        { file: "src/unrelated-session1.ts", additions: 40, deletions: 5 },
      ],
      { [sid]: turns },
      "/repo"
    );
    assertDeepEqual(filtered.map((d) => d.file), ["src/new.ts"]);
  });

  it("defers contiguous net diff to finalization and skips live diff subscriptions when trackSessionDiffs is false", () => {
    const b0 = "line 1\nline 2\nline 3\n";
    const b1 = "line 1\nline 2a\nline 3\n";
    const b2 = "line 1\nline 2b\nline 3\nline 4\n";
    const b3 = "line 1\nline 2c\nline 3\nline 4\n";
    const turns: MessageTurn[] = [
      {
        info: { id: "msg_hist_1", sessionID: sid, role: "assistant", time: { created: 1, completed: 2 } },
        parts: [
          nativeEditPart("he1", "src/multi.ts", b0, b1, 1, 1),
          nativeEditPart("he2", "src/multi.ts", b1, b2, 2, 1),
          nativeEditPart("he3", "src/multi.ts", b2, b3, 1, 1),
        ],
      },
    ];
    let runs = 0;
    createRoot((dispose) => {
      try {
        const memo = createMemo(() => {
          runs++;
          return collectCycleChangedFiles(turns, sid, { trackSessionDiffs: false });
        });
        const initial = memo();
        assertEqual(runs, 1);
        assertDeepEqual(
          initial.map((d) => ({ file: d.file, additions: d.additions, deletions: d.deletions })),
          [{ file: "src/multi.ts", additions: 2, deletions: 1 }]
        );
        // Subsequent session/worktree diff refreshes must NOT re-evaluate historical turns.
        setWorkspace("diffsBySession", sid, [{ file: "src/other.ts", additions: 9, deletions: 0 }]);
        setWorkspace("worktreeDiffsBySession", sid, [{ file: "src/other.ts", additions: 9, deletions: 0 }]);
        assertEqual(memo().length, 1);
        assertEqual(runs, 1);
      } finally {
        setWorkspace("diffsBySession", sid, []);
        setWorkspace("worktreeDiffsBySession", sid, []);
        dispose();
      }
    });
  });

  it("hydrates historical patch and fallback edit turns once when worktree/diffs arrive, then detaches from live edits", () => {
    const patchSid = "ses_hist_hydrate_patch";
    const patchTurns: MessageTurn[] = [
      {
        info: { id: "msg_patch_1", sessionID: patchSid, role: "assistant", time: { created: 1, completed: 2 } },
        parts: [{ id: "prt_patch_1", sessionID: patchSid, messageID: "msg_patch_1", type: "patch", hash: "abc", files: ["src/a.ts"] }],
      },
    ];
    let patchRuns = 0;
    createRoot((dispose) => {
      try {
        const memo = createMemo(() => {
          patchRuns++;
          return collectCycleChangedFiles(patchTurns, patchSid, { trackSessionDiffs: false });
        });
        assertDeepEqual(memo(), []);
        assertEqual(patchRuns, 1);

        // Worktree metadata arrives before session diffs.
        setWorkspace("worktreeBySession", patchSid, {
          sessionID: patchSid,
          directory: "/repo/.hoxi/worktrees/ses_hist_hydrate_patch",
          projectDir: "/repo",
          isolated: true,
          dirty: true,
          ahead: 0,
          behind: 0,
          branch: "hoxi/test",
          baseBranch: "main",
        } as any);
        if (!isServer) {
          assertDeepEqual(memo(), []);
          assertEqual(patchRuns, 2);
        } else {
          assertDeepEqual(collectCycleChangedFiles(patchTurns, patchSid, { trackSessionDiffs: false }), []);
        }

        // Session diffs hydrate: historical patch turn populates once.
        setWorkspace("diffsBySession", patchSid, [{ file: "src/a.ts", additions: 4, deletions: 1 }]);
        const hydratedPatch = isServer
          ? collectCycleChangedFiles(patchTurns, patchSid, { trackSessionDiffs: false })
          : memo();
        assertDeepEqual(
          hydratedPatch.map((d) => ({ file: d.file, additions: d.additions, deletions: d.deletions })),
          [{ file: "src/a.ts", additions: 4, deletions: 1 }]
        );
        if (!isServer) {
          assertEqual(patchRuns, 3);
        }

        // Subsequent live edits in later turns must NOT re-evaluate the hydrated historical turn.
        setWorkspace("diffsBySession", patchSid, [
          { file: "src/a.ts", additions: 4, deletions: 1 },
          { file: "src/later.ts", additions: 20, deletions: 0 },
        ]);
        setWorkspace("worktreeDiffsBySession", patchSid, [{ file: "src/later.ts", additions: 20, deletions: 0 }]);
        if (!isServer) {
          assertEqual(memo().length, 1);
          assertEqual(patchRuns, 3);
        }
      } finally {
        setWorkspace("diffsBySession", patchSid, undefined as any);
        setWorkspace("worktreeDiffsBySession", patchSid, undefined as any);
        setWorkspace("worktreeBySession", patchSid, undefined as any);
        dispose();
      }
    });

    const fallbackSid = "ses_hist_hydrate_fallback";
    const fallbackTurns: MessageTurn[] = [
      {
        info: { id: "msg_fb_1", sessionID: fallbackSid, role: "assistant", time: { created: 1, completed: 2 } },
        parts: [
          {
            id: "prt_fb_1",
            sessionID: fallbackSid,
            messageID: "msg_fb_1",
            type: "tool",
            callID: "call_fb_1",
            tool: "edit",
            state: {
              status: "completed",
              input: { filePath: "src/b.ts" },
              output: "ok",
              title: "Edit src/b.ts",
              metadata: {},
              time: { start: 1, end: 2 },
            },
          },
        ],
      },
    ];
    let fbRuns = 0;
    createRoot((dispose) => {
      try {
        const memo = createMemo(() => {
          fbRuns++;
          return collectCycleChangedFiles(fallbackTurns, fallbackSid, { trackSessionDiffs: false });
        });
        assertDeepEqual(memo(), []);
        assertEqual(fbRuns, 1);

        setWorkspace("diffsBySession", fallbackSid, [{ file: "src/b.ts", additions: 7, deletions: 2 }]);
        const hydratedFb = isServer
          ? collectCycleChangedFiles(fallbackTurns, fallbackSid, { trackSessionDiffs: false })
          : memo();
        assertDeepEqual(
          hydratedFb.map((d) => ({ file: d.file, additions: d.additions, deletions: d.deletions })),
          [{ file: "src/b.ts", additions: 7, deletions: 2 }]
        );
        if (!isServer) {
          assertEqual(fbRuns, 2);
        }

        setWorkspace("diffsBySession", fallbackSid, [
          { file: "src/b.ts", additions: 7, deletions: 2 },
          { file: "src/c.ts", additions: 9, deletions: 0 },
        ]);
        if (!isServer) {
          assertEqual(memo().length, 1);
          assertEqual(fbRuns, 2);
        }

        // Worktree diffs arriving later than non-empty diffsBySession still hydrate
        // missing patch payloads once, then detach from subsequent live edits.
        const wtPatch = "--- a/src/b.ts\n+++ b/src/b.ts\n@@ -1,2 +1,7 @@\n-old\n+new\n";
        setWorkspace("worktreeDiffsBySession", fallbackSid, [
          { file: "src/b.ts", additions: 7, deletions: 2, patch: wtPatch },
        ]);
        const enrichedFb = isServer
          ? collectCycleChangedFiles(fallbackTurns, fallbackSid, { trackSessionDiffs: false })
          : memo();
        assertEqual(enrichedFb[0]?.patch, wtPatch);
        if (!isServer) {
          assertEqual(fbRuns, 3);
        }

        setWorkspace("worktreeDiffsBySession", fallbackSid, [
          { file: "src/b.ts", additions: 7, deletions: 2, patch: wtPatch },
          { file: "src/d.ts", additions: 12, deletions: 0 },
        ]);
        if (!isServer) {
          assertEqual(memo().length, 1);
          assertEqual(fbRuns, 3);
        }
      } finally {
        setWorkspace("diffsBySession", fallbackSid, undefined as any);
        setWorkspace("worktreeDiffsBySession", fallbackSid, undefined as any);
        dispose();
      }
    });
  });
});
