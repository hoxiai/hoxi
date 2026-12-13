// web/src/__tests__/intake.test.ts
import { isSafeNonHttpLinkHref } from "../components/timeline/MarkdownInline";
import {
  buildPortalConversationEntries,
  formatPortalDuration,
  groupSanitizedTurns,
  selectMatchingPortalTimeline,
  summarizeTimelineDiff,
} from "../components/tasks/portal-timeline-helpers";
import {
  extractPortalRouteToken,
  intakeAPI,
  type IntakeTaskComment,
  type IntakeTaskItem,
  type SanitizedExecutionTurn,
} from "../services/intake-api";
import {
  allIntakeTasks,
  collectPendingCollabProjects,
  countPendingCollabForProject,
  countPendingCollabTotal,
  formatFullDateTime,
  formatSubmittedTime,
  formatTimestampISO,
  handleIntakeUpdatedEvent,
  intakeTasks,
  isIntakeTaskExpanded,
  loadAllIntakeTasks,
  loadIntakeLinks,
  loadIntakeTasks,
  mountTesterPortal,
  parseScopedPathInput,
  pendingIntakeCountForProject,
  pendingIntakeProjects,
  pendingIntakeTotalCount,
  portalAuthFailed,
  portalProjectName,
  refreshActivePortalTimeline,
  refreshPortalInfo,
  registerPendingCollabSource,
  resetIntakeState,
  resetScopedIntakeTasks,
  startIntakeTasksPolling,
  submitTesterNewTask,
  toggleIntakeTaskExpanded,
  updateIntakeTaskStatus,
} from "../store/workspace";
import { assertEqual, assertTrue, describe, it } from "./test-harness";
import { installIntakeFixture } from "./intake-fixture";

function withIntake(name: string, test: () => Promise<void>) {
  it(name, async () => {
    const restore = installIntakeFixture();
    try { await test(); } finally { restore(); }
  });
}

describe("QA intake portal route & store helpers", () => {
  it("makes no requests or poll subscriptions without a QA adapter and fails writes closed", async () => {
    assertEqual(intakeAPI, undefined);
    const originals = { fetch: globalThis.fetch, setInterval: globalThis.setInterval, setTimeout: globalThis.setTimeout };
    let calls = 0;
    const count = () => ++calls;
    Object.assign(globalThis, {
      fetch: async () => { calls++; return Response.json({}); },
      setInterval: count, setTimeout: count,
    });
    try {
      assertEqual((await loadAllIntakeTasks()).length, 0);
      assertEqual((await loadIntakeTasks("/repo")).length, 0);
      assertEqual((await loadIntakeLinks("/repo")).length, 0);
      handleIntakeUpdatedEvent("/repo");
      startIntakeTasksPolling("/repo")();
      mountTesterPortal("hqa_" + "a".repeat(32))();
      const [write] = await Promise.allSettled([updateIntakeTaskStatus({ taskId: "old", status: "resolved" })]);
      assertEqual(write.status, "rejected");
      assertEqual(calls, 0);
    } finally {
      Object.assign(globalThis, originals);
    }
  });

  it("clears folder counts and ignores late snapshots after the extension detaches", async () => {
    const task: IntakeTaskItem = {
      id: "qa-1", linkId: "old", submitterLabel: "Tester", projectName: "Extra", directory: "/extra",
      title: "Test", description: "Report", status: "staged", createdAt: 1, updatedAt: 1,
    };
    let finish!: (items: IntakeTaskItem[]) => void;
    const late = new Promise<IntakeTaskItem[]>((resolve) => { finish = resolve; });
    const restore = installIntakeFixture({ listTasks: async (dir) => dir ? late : [task] });
    try {
      await loadAllIntakeTasks();
      assertEqual(countPendingCollabForProject("/repo", ["/extra", "/extra/.hoxi/worktrees/one"]), 1);
      const loading = loadIntakeTasks("/extra");
      restore();
      finish([task]);
      await loading;
      assertEqual(countPendingCollabTotal(), 0);
      assertEqual(countPendingCollabForProject("/repo", ["/extra"]), 0);
      assertEqual(intakeTasks().length, 0);
    } finally {
      finish([]);
      restore();
    }
  });

  it("clears the current portal on detail or write 401 but ignores a previous mount's 401", async () => {
    const unauthorized = Object.assign(new Error("revoked"), { status: 401 });
    let rejectOld!: (err: Error) => void;
    const old = new Promise<never>((_, reject) => { rejectOld = reject; });
    let closed = 0;
    const restore = installIntakeFixture({
      getPortalInfo: async (token) => ({ projectName: token, label: "", tasks: [] }),
      connectPortalStream: () => () => { closed++; },
      getPortalTimeline: async (token) => { if (token === "old") return old; throw unauthorized; },
      submitPortalTask: async () => { throw unauthorized; },
    });
    try {
      const stopOld = mountTesterPortal("old");
      const late = refreshActivePortalTimeline("task");
      mountTesterPortal("current");
      stopOld();
      rejectOld(unauthorized);
      await late;
      await refreshPortalInfo();
      assertEqual(portalProjectName(), "current");
      await refreshActivePortalTimeline("task");
      assertTrue(portalAuthFailed());
      assertEqual(portalProjectName(), "");
      mountTesterPortal("another");
      await refreshPortalInfo();
      await Promise.allSettled([submitTesterNewTask({ title: "test", description: "details" })]);
      assertTrue(portalAuthFailed());
      assertEqual(portalProjectName(), "");
      assertEqual(closed, 3);
    } finally { restore(); }
  });

  it("extracts valid hqa_ portal tokens and rejects desktop or malformed paths", () => {
    const validTok = "hqa_" + "a1b2c3d4".repeat(8);
    assertEqual(extractPortalRouteToken(`/qa/${validTok}`), validTok);
    assertEqual(extractPortalRouteToken(`/qa/${validTok}/`), validTok);
    assertEqual(extractPortalRouteToken("/"), null);
    assertEqual(extractPortalRouteToken("/qa/"), null);
    assertEqual(extractPortalRouteToken("/qa/short"), null);
    assertEqual(extractPortalRouteToken(`/qa/${validTok}/extra`), null);
    assertEqual(extractPortalRouteToken(`/qa/${validTok.toUpperCase()}`), null);
  });

  it("defaults staged and reopened tasks to expanded and remembers manual toggles", () => {
    assertTrue(isIntakeTaskExpanded("tsk_staged_1", "staged"));
    assertTrue(isIntakeTaskExpanded("tsk_reopen_1", "reopened"));
    assertEqual(isIntakeTaskExpanded("tsk_done_1", "resolved"), false);

    toggleIntakeTaskExpanded("tsk_staged_1", "staged");
    assertEqual(isIntakeTaskExpanded("tsk_staged_1", "staged"), false);

    toggleIntakeTaskExpanded("tsk_done_1", "resolved");
    assertTrue(isIntakeTaskExpanded("tsk_done_1", "resolved"));
  });

  it("blocks unsafe markdown link schemes while allowing anchors and mailto/tel", () => {
    assertTrue(isSafeNonHttpLinkHref("#section-1"));
    assertTrue(isSafeNonHttpLinkHref("mailto:qa@example.com"));
    assertTrue(isSafeNonHttpLinkHref("tel:+8613800138000"));
    assertEqual(isSafeNonHttpLinkHref("#"), false);
    assertEqual(isSafeNonHttpLinkHref(""), false);
    assertEqual(isSafeNonHttpLinkHref("javascript:alert(1)"), false);
    assertEqual(isSafeNonHttpLinkHref("JavaScript:prompt(1)"), false);
    assertEqual(isSafeNonHttpLinkHref("vbscript:msgbox(1)"), false);
    assertEqual(isSafeNonHttpLinkHref("data:text/html,<script>alert(1)</script>"), false);
  });

  it("folds consecutive tool/todo steps into activity groups and aggregates +/- diff counts", () => {
    const turns: SanitizedExecutionTurn[] = [
      {
        id: "t1",
        createdAt: 1000,
        steps: [
          { id: "s1", kind: "tool", category: "read", label: "Read Login.tsx", status: "completed", startTime: 1000, endTime: 1200 },
          { id: "s2", kind: "todo", label: "Plan", todos: [{ content: "Inspect bug", status: "in_progress" }] },
          {
            id: "s3",
            kind: "tool",
            category: "edit",
            label: "Edit Login.tsx",
            status: "completed",
            additions: 10,
            deletions: 3,
            files: [{ file: "Login.tsx", additions: 10, deletions: 3 }],
            startTime: 1200,
            endTime: 2500,
          },
          { id: "s4", kind: "todo", label: "Plan", todos: [{ content: "Inspect bug", status: "completed" }, { content: "Verify", status: "completed" }] },
        ],
      },
      {
        id: "t2",
        createdAt: 2600,
        steps: [
          {
            id: "s5",
            kind: "tool",
            category: "edit",
            label: "Edit Login.tsx + auth.ts",
            status: "completed",
            additions: 7,
            deletions: 2,
            files: [
              { file: "Login.tsx", additions: 4, deletions: 1 },
              { file: "auth.ts", additions: 3, deletions: 1 },
            ],
            startTime: 2600,
            endTime: 3400,
          },
          {
            id: "s6",
            kind: "tool",
            category: "edit",
            label: "Edit Broken.tsx",
            status: "error",
            additions: 99,
            deletions: 50,
            files: [{ file: "Broken.tsx", additions: 99, deletions: 50 }],
          },
          { id: "s7", kind: "text", text: "Root cause fixed. Ready for retest." },
        ],
      },
    ];

    const segments = groupSanitizedTurns(turns);
    assertEqual(segments.length, 2);
    assertEqual(segments[0].kind, "activity");
    assertEqual(segments[1].kind, "text");
    if (segments[0].kind === "activity") {
      assertEqual(segments[0].toolCount, 4);
      assertEqual(segments[0].latestTodos.length, 2);
      assertEqual(segments[0].hasError, true);
      assertEqual(segments[0].diff.additions, 17);
      assertEqual(segments[0].diff.deletions, 5);
      assertEqual(segments[0].diff.files.length, 2);
      assertEqual(segments[0].diff.files[0].file, "Login.tsx");
      assertEqual(segments[0].diff.files[0].additions, 14);
      assertEqual(segments[0].diff.files[0].deletions, 4);
      assertEqual(segments[0].diff.files[1].file, "auth.ts");
      assertEqual(segments[0].diff.files[1].additions, 3);
    }

    const total = summarizeTimelineDiff(turns);
    assertEqual(total.additions, 17);
    assertEqual(total.deletions, 5);
    assertEqual(total.files.length, 2);
    assertEqual(formatPortalDuration(1000, 3400), "2.4s");
    assertEqual(formatPortalDuration(0, 65000), "");
    assertEqual(formatPortalDuration(1000, 76000), "1m 15s");
  });

  it("interleaves execution turns and follow-up comments chronologically", () => {
    const turns: SanitizedExecutionTurn[] = [
      { id: "turn_1", createdAt: 2000, steps: [{ id: "p1", kind: "text", text: "Round 1 fix" }] },
      { id: "turn_2", createdAt: 2500, steps: [{ id: "p2", kind: "text", text: "Round 1 summary" }] },
      { id: "turn_3", createdAt: 5000, steps: [{ id: "p3", kind: "text", text: "Round 2 fix" }] },
    ];
    const comments: IntakeTaskComment[] = [
      { id: "c0", authorRole: "tester", action: "submit", text: "initial", createdAt: 1000 },
      { id: "c1", authorRole: "developer", action: "awaiting_retest", text: "Please retest", createdAt: 3000 },
      { id: "c2", authorRole: "tester", action: "reopen", text: "Still fails on mobile", createdAt: 4000 },
      { id: "c3", authorRole: "tester", action: "pass", text: "Looks good", createdAt: 6000 },
    ];

    const entries = buildPortalConversationEntries(turns, comments);
    assertEqual(entries.length, 5);
    assertEqual(entries[0].kind, "execution");
    if (entries[0].kind === "execution") assertEqual(entries[0].turns.length, 2);
    assertEqual(entries[1].kind, "comment");
    if (entries[1].kind === "comment") assertEqual(entries[1].comment.id, "c1");
    assertEqual(entries[2].kind, "comment");
    if (entries[2].kind === "comment") assertEqual(entries[2].comment.id, "c2");
    assertEqual(entries[3].kind, "execution");
    if (entries[3].kind === "execution") assertEqual(entries[3].turns.length, 1);
    assertEqual(entries[4].kind, "comment");
    if (entries[4].kind === "comment") assertEqual(entries[4].comment.id, "c3");

    const tlA = { taskId: "tsk_a", busy: false, turns };
    assertEqual(selectMatchingPortalTimeline("tsk_a", tlA), tlA);
    assertEqual(selectMatchingPortalTimeline("tsk_b", tlA), null);
    assertEqual(selectMatchingPortalTimeline(null, tlA), null);
  });

  it("splits consecutive tool groups cleanly across developer continuation notices", () => {
    const turns: SanitizedExecutionTurn[] = [
      {
        id: "a1",
        createdAt: 1000,
        steps: [
          { id: "s1", kind: "tool", category: "read", label: "Read Export.tsx", status: "completed" },
        ],
      },
      {
        id: "u2",
        createdAt: 2000,
        steps: [
          { id: "u2_notice", kind: "notice", category: "developer_followup" },
        ],
      },
      {
        id: "a2",
        createdAt: 2100,
        steps: [
          { id: "s2", kind: "tool", category: "edit", label: "Edit Export.tsx", status: "completed" },
          { id: "s3", kind: "text", text: "Continued fix complete." },
        ],
      },
    ];

    const segments = groupSanitizedTurns(turns);
    assertEqual(segments.length, 4);
    assertEqual(segments[0].kind, "activity");
    assertEqual(segments[1].kind, "notice");
    assertEqual(segments[2].kind, "activity");
    assertEqual(segments[3].kind, "text");
    if (segments[0].kind === "activity") assertEqual(segments[0].toolCount, 1);
    if (segments[1].kind === "notice") assertEqual(segments[1].category, "developer_followup");
    if (segments[2].kind === "activity") assertEqual(segments[2].toolCount, 1);
  });

  it("parses comma, CJK delimiter, and newline scoped path lists without duplicates", () => {
    assertEqual(
      parseScopedPathInput("internal/auth, config，migrations、internal/auth\nweb/src/policy; ").join(","),
      "internal/auth,config,migrations,web/src/policy"
    );
    assertEqual(parseScopedPathInput("   \n , ").length, 0);
  });

  it("formats submission timestamps for same-year, cross-year, seconds, and invalid values", () => {
    const now = new Date(2026, 11, 1, 12, 0, 0).getTime();
    const sameYear = new Date(2026, 10, 28, 9, 5, 7).getTime();
    const prevYear = new Date(2025, 0, 4, 23, 45, 9).getTime();

    assertEqual(formatSubmittedTime(sameYear, now), "11-28 09:05");
    assertEqual(formatSubmittedTime(Math.floor(sameYear / 1000), now), "11-28 09:05");
    assertEqual(formatSubmittedTime(prevYear, now), "2025-01-04 23:45");
    assertEqual(formatFullDateTime(sameYear), "2026-11-28 09:05:07");
    assertEqual(formatTimestampISO(sameYear), new Date(sameYear).toISOString());

    assertEqual(formatSubmittedTime(0, now), "");
    assertEqual(formatSubmittedTime(1, now), "");
    assertEqual(formatSubmittedTime(undefined, now), "");
    assertEqual(formatSubmittedTime(Number.NaN, now), "");
    assertEqual(formatFullDateTime(-5), "");
    assertEqual(formatFullDateTime(1), "");
    assertEqual(formatTimestampISO(0), undefined);
    assertEqual(formatTimestampISO(1), undefined);
  });

  withIntake("tracks cross-project pending counts with fine-grained per-project isolation and worktree normalization", async () => {
    const originalFetch = globalThis.fetch;
    let payload: Array<Record<string, unknown>> = [
      {
        id: "tsk_a1",
        linkId: "lnk_a",
        submitterLabel: "QA-1",
        directory: "/repo-a",
        projectName: "Repo A",
        title: "Staged A",
        description: "desc",
        status: "staged",
        createdAt: 1000,
        updatedAt: 1000,
      },
      {
        id: "tsk_a2",
        linkId: "lnk_a",
        submitterLabel: "QA-1",
        directory: "/repo-a",
        projectName: "Repo A",
        title: "Done A",
        description: "desc",
        status: "resolved",
        createdAt: 1100,
        updatedAt: 1100,
      },
      {
        id: "tsk_b1",
        linkId: "lnk_b",
        submitterLabel: "QA-2",
        directory: "/repo-b/",
        projectName: "Repo B",
        title: "Reopened B",
        description: "desc",
        status: "reopened",
        createdAt: 2000,
        updatedAt: 2000,
      },
      {
        id: "tsk_b2",
        linkId: "lnk_b",
        submitterLabel: "QA-2",
        directory: "/repo-b-extra",
        projectName: "Repo B Extra",
        title: "Staged B2",
        description: "desc",
        status: "staged",
        createdAt: 2500,
        updatedAt: 2500,
      },
    ];
    let fetchCount = 0;
    const fetchedUrls: string[] = [];
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/api/hoxi/intake/tasks")) {
        fetchCount++;
        fetchedUrls.push(url);
        return Response.json({ tasks: payload });
      }
      return Response.json({});
    }) as typeof fetch;

    resetIntakeState();
    try {
      await loadAllIntakeTasks();
      assertEqual(pendingIntakeCountForProject("/repo-a"), 1);
      assertEqual(pendingIntakeCountForProject("/repo-a/.hoxi/worktrees/fix-1"), 1);
      assertEqual(pendingIntakeCountForProject("/repo-b"), 1);
      assertEqual(
        pendingIntakeCountForProject("/repo-b", [{ path: "/repo-b" }, { path: "/repo-b-extra" }]),
        2
      );
      assertEqual(pendingIntakeCountForProject("/repo-empty"), 0);
      assertEqual(pendingIntakeTotalCount(), 3);
      assertEqual(pendingIntakeProjects()[0].directory, "/repo-b-extra");

      // Scoped reset (e.g. closing Tasks panel on an empty directory) preserves global counts.
      resetScopedIntakeTasks();
      assertEqual(pendingIntakeTotalCount(), 3);

      // Incremental update reflects new pending count cleanly.
      payload = [
        ...payload,
        {
          id: "tsk_b3",
          linkId: "lnk_b",
          submitterLabel: "QA-2",
          directory: "/repo-b",
          projectName: "Repo B",
          title: "Second B",
          description: "desc",
          status: "staged",
          createdAt: 3000,
          updatedAt: 3000,
        },
      ];
      await loadAllIntakeTasks();
      assertEqual(pendingIntakeCountForProject("/repo-b"), 2);
      assertEqual(pendingIntakeTotalCount(), 4);

      // Scoped worktree load strips worktree suffix so tasks still resolve to the project root.
      await loadIntakeTasks("/repo-a/.hoxi/worktrees/fix-1");
      assertEqual(fetchedUrls[fetchedUrls.length - 1], "/api/hoxi/intake/tasks?directory=%2Frepo-a");

      // Rapid SSE burst debounces into a single fetch.
      const beforeBurst = fetchCount;
      handleIntakeUpdatedEvent("/repo-b");
      handleIntakeUpdatedEvent("/repo-b");
      handleIntakeUpdatedEvent("/repo-a");
      await new Promise((r) => setTimeout(r, 220));
      assertEqual(fetchCount - beforeBurst, 1, "SSE burst must coalesce into one fetch");
    } finally {
      resetIntakeState();
      globalThis.fetch = originalFetch;
    }
  });

  withIntake("keeps project task list and sidebar badge counts consistent when an older global fetch finishes after a newer scoped fetch", async () => {
    const originalFetch = globalThis.fetch;
    let resolveGlobal!: (res: Response) => void;
    let resolveScoped!: (res: Response) => void;
    globalThis.fetch = ((input: RequestInfo | URL) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("directory=")) {
        return new Promise<Response>((resolve) => { resolveScoped = resolve; });
      }
      return new Promise<Response>((resolve) => { resolveGlobal = resolve; });
    }) as typeof fetch;

    resetIntakeState();
    try {
      const globalPromise = loadAllIntakeTasks();
      const scopedPromise = loadIntakeTasks("/repo-a");

      // Scoped fetch resolves first: task is already resolved (0 pending).
      resolveScoped(Response.json({
        tasks: [
          {
            id: "tsk_a1",
            linkId: "lnk_a",
            submitterLabel: "QA-1",
            directory: "/repo-a",
            projectName: "Repo A",
            title: "Fixed Bug",
            description: "desc",
            status: "resolved",
            createdAt: 1000,
            updatedAt: 2000,
          },
        ],
      }));
      await scopedPromise;
      assertEqual(intakeTasks().length, 1);
      assertEqual(intakeTasks()[0].status, "resolved");
      assertEqual(pendingIntakeCountForProject("/repo-a"), 0);
      assertEqual(pendingIntakeTotalCount(), 0);

      // Earlier global fetch resolves later with stale "staged" snapshot for /repo-a
      // plus a fresh pending item in /repo-b.
      resolveGlobal(Response.json({
        tasks: [
          {
            id: "tsk_a1",
            linkId: "lnk_a",
            submitterLabel: "QA-1",
            directory: "/repo-a",
            projectName: "Repo A",
            title: "Fixed Bug",
            description: "desc",
            status: "staged",
            createdAt: 1000,
            updatedAt: 1000,
          },
          {
            id: "tsk_b1",
            linkId: "lnk_b",
            submitterLabel: "QA-2",
            directory: "/repo-b",
            projectName: "Repo B",
            title: "Other Pending",
            description: "desc",
            status: "staged",
            createdAt: 1500,
            updatedAt: 1500,
          },
        ],
      }));
      await globalPromise;

      // /repo-a MUST remain resolved with 0 pending (never regress to 1), while /repo-b updates to 1.
      assertEqual(intakeTasks()[0].status, "resolved");
      assertEqual(pendingIntakeCountForProject("/repo-a"), 0);
      assertEqual(pendingIntakeCountForProject("/repo-b"), 1);
      assertEqual(pendingIntakeTotalCount(), 1);
      assertEqual(pendingIntakeProjects().map((p) => `${p.directory}:${p.count}`).join(","), "/repo-b:1");
    } finally {
      resetIntakeState();
      globalThis.fetch = originalFetch;
    }
  });

  withIntake("aggregates store-level pending collab sources across projects and cleans up on unregister", async () => {
    const originalFetch = globalThis.fetch;
    globalThis.fetch = (async () =>
      Response.json({
        tasks: [
          {
            id: "tsk_base",
            linkId: "lnk_a",
            submitterLabel: "QA-1",
            directory: "/repo-a",
            projectName: "",
            title: "QA Item",
            description: "desc",
            status: "staged",
            createdAt: 1000,
            updatedAt: 1000,
          },
        ],
      })) as typeof fetch;

    resetIntakeState();
    const unregister = registerPendingCollabSource("test-ext", {
      countForProject: (dir) => (dir === "/repo-a" ? 2 : dir === "/repo-c" ? 3 : 0),
      totalCount: () => 5,
      projects: () => [
        { directory: "/repo-a/", projectName: "Repo A Name", count: 2, latestUpdatedAt: 2500 },
        { directory: "/repo-c", projectName: "Repo C", count: 3, latestUpdatedAt: 3000 },
      ],
    });
    try {
      await loadAllIntakeTasks();
      assertEqual(countPendingCollabForProject("/repo-a"), 3);
      assertEqual(countPendingCollabTotal(), 6);
      const merged = collectPendingCollabProjects();
      assertEqual(merged.length, 2);
      assertEqual(merged[0].directory, "/repo-c");
      assertEqual(merged[0].count, 3);
      assertEqual(merged[1].directory, "/repo-a");
      assertEqual(merged[1].count, 3);
      assertEqual(merged[1].projectName, "Repo A Name");
      assertEqual(merged[1].latestUpdatedAt, 2500);

      unregister();
      assertEqual(countPendingCollabForProject("/repo-a"), 1);
      assertEqual(countPendingCollabTotal(), 1);
      assertEqual(collectPendingCollabProjects().length, 1);
    } finally {
      unregister();
      resetIntakeState();
      globalThis.fetch = originalFetch;
    }
  });

  withIntake("preserves a newly mutated task without dropping sibling tasks returned by an in-flight global fetch", async () => {
    const originalFetch = globalThis.fetch;
    let resolveGlobal!: (res: Response) => void;
    globalThis.fetch = ((input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (init?.method === "POST" || url.includes("/status")) {
        return Promise.resolve(
          Response.json({
            id: "tsk_a1",
            linkId: "lnk_a",
            submitterLabel: "QA-1",
            directory: "/repo-a",
            projectName: "Repo A",
            title: "Task A",
            description: "desc",
            status: "resolved",
            createdAt: 1000,
            updatedAt: 3000,
          })
        );
      }
      return new Promise<Response>((resolve) => { resolveGlobal = resolve; });
    }) as typeof fetch;

    resetIntakeState();
    try {
      // Seed directory scope so intakeTasks() mirrors /repo-a.
      const globalPromise = loadAllIntakeTasks();

      // While global refresh is in flight, resolve Task A via single-item mutation.
      await updateIntakeTaskStatus({ taskId: "tsk_a1", status: "resolved" });
      assertEqual(pendingIntakeCountForProject("/repo-a"), 0);
      assertEqual(pendingIntakeTotalCount(), 0);

      // In-flight global refresh completes with stale Task A (staged) AND new sibling Task B (staged).
      resolveGlobal(
        Response.json({
          tasks: [
            {
              id: "tsk_a1",
              linkId: "lnk_a",
              submitterLabel: "QA-1",
              directory: "/repo-a",
              projectName: "Repo A",
              title: "Task A",
              description: "desc",
              status: "staged",
              createdAt: 1000,
              updatedAt: 1000,
            },
            {
              id: "tsk_a2",
              linkId: "lnk_a",
              submitterLabel: "QA-2",
              directory: "/repo-a",
              projectName: "Repo A",
              title: "New Task B",
              description: "desc",
              status: "staged",
              createdAt: 2000,
              updatedAt: 2000,
            },
          ],
        })
      );
      await globalPromise;

      // Task A MUST keep its newer "resolved" status, AND sibling Task B MUST NOT be dropped.
      const byID = new Map(allIntakeTasks().map((item) => [item.id, item]));
      assertEqual(byID.get("tsk_a1")?.status, "resolved");
      assertEqual(byID.get("tsk_a2")?.status, "staged");
      assertEqual(pendingIntakeCountForProject("/repo-a"), 1);
      assertEqual(pendingIntakeTotalCount(), 1);
    } finally {
      resetIntakeState();
      globalThis.fetch = originalFetch;
    }
  });

  withIntake("ignores a late single-item awaiting_retest response after a global refresh already observed tester reopen", async () => {
    const originalFetch = globalThis.fetch;
    let resolveLateRetest!: (res: Response) => void;
    let refreshMode: "updatedAt" | "sameMsRevision" = "updatedAt";
    globalThis.fetch = ((input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (init?.method === "POST" || url.includes("/status")) {
        return new Promise<Response>((resolve) => {
          resolveLateRetest = resolve;
        });
      }
      return Promise.resolve(
        Response.json({
          tasks: [
            {
              id: "tsk_race_1",
              linkId: "lnk_a",
              submitterLabel: "QA-1",
              directory: "/repo-a",
              projectName: "Repo A",
              title: "Reopened Task",
              description: "desc",
              status: "reopened",
              createdAt: 1000,
              updatedAt: refreshMode === "updatedAt" ? 3000 : 2000,
              ...(refreshMode === "sameMsRevision" ? { revision: 3 } : {}),
            },
          ],
        })
      );
    }) as typeof fetch;

    resetIntakeState();
    try {
      // Case 1: Global refresh shows tester reopened (updatedAt=3000) before earlier awaiting_retest (updatedAt=2000) returns.
      const retestPromise = updateIntakeTaskStatus({
        taskId: "tsk_race_1",
        status: "awaiting_retest",
      });
      await loadAllIntakeTasks();
      assertEqual(allIntakeTasks()[0]?.status, "reopened");
      assertEqual(pendingIntakeCountForProject("/repo-a"), 1);
      assertEqual(pendingIntakeTotalCount(), 1);

      resolveLateRetest(
        Response.json({
          id: "tsk_race_1",
          linkId: "lnk_a",
          submitterLabel: "QA-1",
          directory: "/repo-a",
          projectName: "Repo A",
          title: "Reopened Task",
          description: "desc",
          status: "awaiting_retest",
          createdAt: 1000,
          updatedAt: 2000,
        })
      );
      await retestPromise;

      assertEqual(allIntakeTasks()[0]?.status, "reopened");
      assertEqual(pendingIntakeCountForProject("/repo-a"), 1);
      assertEqual(pendingIntakeTotalCount(), 1);

      // Case 2: Same-millisecond tie broken cleanly by monotonic server revision.
      resetIntakeState();
      refreshMode = "sameMsRevision";
      const sameMsRetest = updateIntakeTaskStatus({
        taskId: "tsk_race_1",
        status: "awaiting_retest",
      });
      await loadAllIntakeTasks();
      assertEqual(allIntakeTasks()[0]?.status, "reopened");
      assertEqual(pendingIntakeTotalCount(), 1);

      resolveLateRetest(
        Response.json({
          id: "tsk_race_1",
          linkId: "lnk_a",
          submitterLabel: "QA-1",
          directory: "/repo-a",
          projectName: "Repo A",
          title: "Reopened Task",
          description: "desc",
          status: "awaiting_retest",
          createdAt: 1000,
          updatedAt: 2000,
          revision: 2,
        })
      );
      await sameMsRetest;

      assertEqual(allIntakeTasks()[0]?.status, "reopened");
      assertEqual(pendingIntakeCountForProject("/repo-a"), 1);
      assertEqual(pendingIntakeTotalCount(), 1);
    } finally {
      resetIntakeState();
      globalThis.fetch = originalFetch;
    }
  });
});
