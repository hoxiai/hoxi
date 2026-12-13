import type { ConvoyPlan } from "../services/orchestration-api";
import { loadIntakeTasks, resetIntakeState, startIntakeTasksPolling } from "../store/intake";
import { evictCachedConvoyPlan } from "../store/orchestration";
import { loadSchedules, startSchedulesPolling } from "../store/schedules";
import {
  loadTaskOverviewPlans, resetTaskOverviewPlans, startTaskOverviewPolling,
  taskOverviewFailed, taskOverviewLoading, taskOverviewPlans,
} from "../store/task-overview";
import { assertEqual, describe, it } from "./test-harness";
import { installIntakeFixture } from "./intake-fixture";

const active: ConvoyPlan = {
  id: "plan_slow_poll", title: "Convoy", directory: "/repo", concurrency: 2,
  status: "running", tasks: [], createdAt: 1, updatedAt: 2,
};

describe("task overview polling", () => {
  it("skips poll ticks while a previous plan load is still pending", async () => {
    const fetchers = { byDirectory: async () => [active], bySession: async () => [] };
    const originals = { setInterval: globalThis.setInterval, clearInterval: globalThis.clearInterval, fetch: globalThis.fetch };
    let tick = () => {};
    let requests = 0;
    Object.assign(globalThis, {
      setInterval: (callback: () => void) => { tick = callback; return 1; },
      clearInterval: () => { tick = () => {}; },
      fetch: async () => { requests++; return Response.json([active]); },
    });
    const stop = startTaskOverviewPolling("/repo", []);
    let resolveSlow!: (plans: ConvoyPlan[]) => void;
    const slowResponse = new Promise<ConvoyPlan[]>((resolve) => { resolveSlow = resolve; });
    try {
      await loadTaskOverviewPlans("/repo", [], fetchers);
      const loading = loadTaskOverviewPlans("/repo", [], { ...fetchers, byDirectory: () => slowResponse });
      tick();
      tick();
      assertEqual(requests, 0);
      resolveSlow([{ ...active, title: "Updated after slow load" }]);
      await loading;
      assertEqual(taskOverviewPlans()[0].title, "Updated after slow load");
      tick();
      assertEqual(requests, 1);
      await new Promise((resolve) => setTimeout(resolve, 0));
      assertEqual(taskOverviewLoading(), false);
    } finally {
      resolveSlow([]);
      stop();
      resetTaskOverviewPlans();
      Object.assign(globalThis, originals);
    }
  });

  it("keeps the latest plan when directory and session reads straddle a retry", async () => {
    try {
      await loadTaskOverviewPlans("/repo", ["child"], {
        byDirectory: async () => [active],
        bySession: async () => [{ ...active, updatedAt: 1, status: "failed" }],
      });
      assertEqual(taskOverviewPlans()[0].status, "running");
      await loadTaskOverviewPlans("/repo", ["child"], {
        byDirectory: async () => [{ ...active, status: "succeeded" }],
        bySession: async () => [active],
      });
      assertEqual(taskOverviewPlans()[0].status, "succeeded");
    } finally {
      resetTaskOverviewPlans();
    }
  });

  it("drops evicted plans immediately and ignores a late list containing them", async () => {
    const removed = { ...active, id: "plan_removed_from_overview" };
    const fetchers = { byDirectory: async () => [removed], bySession: async () => [] };
    try {
      await loadTaskOverviewPlans("/repo", [], fetchers);
      assertEqual(taskOverviewPlans().length, 1);
      const loading = loadTaskOverviewPlans("/repo", [], fetchers);
      evictCachedConvoyPlan(removed.id);
      assertEqual(taskOverviewPlans().length, 0, "removed plan is still visible");
      await loading;
      assertEqual(taskOverviewPlans().length, 0, "late snapshot revived the removed plan");
    } finally {
      resetTaskOverviewPlans();
    }
  });

  it("waits for slow session reads even when the directory fails and preserves partial results", async () => {
    let finish!: (plans: ConvoyPlan[]) => void;
    const slow = new Promise<ConvoyPlan[]>((resolve) => { finish = resolve; });
    try {
      const loading = loadTaskOverviewPlans("/repo", ["child"], {
        byDirectory: async () => { throw new Error("offline"); },
        bySession: () => slow,
      });
      await new Promise((resolve) => setTimeout(resolve, 0));
      assertEqual(taskOverviewLoading(), true);
      finish([active]);
      await loading;
      assertEqual(taskOverviewPlans()[0].id, active.id);
      assertEqual(taskOverviewFailed(), true);
      await loadTaskOverviewPlans("/repo", ["child"], {
        byDirectory: async () => [],
        bySession: async () => { throw new Error("offline"); },
      });
      assertEqual(taskOverviewPlans()[0].id, active.id);
      await loadTaskOverviewPlans("/other", [], { byDirectory: async () => [], bySession: async () => [] });
      assertEqual(taskOverviewPlans().length, 0);
      assertEqual(taskOverviewFailed(), false);
    } finally {
      finish([]);
      resetTaskOverviewPlans();
    }
  });

  it("releases the QA poll on detach and ignores a queued tick after reattachment", () => {
    const originals = { setInterval: globalThis.setInterval, clearInterval: globalThis.clearInterval };
    let tick = () => {};
    let clears = 0;
    let calls = 0;
    Object.assign(globalThis, {
      setInterval: (callback: () => void) => { tick = callback; return 1; },
      clearInterval: () => { clears++; },
    });
    const restore = installIntakeFixture();
    const stop = startIntakeTasksPolling("/old");
    try {
      restore();
      assertEqual(clears, 1);
      const detach = installIntakeFixture({ listTasks: async () => { calls++; return []; } });
      try {
        const queued = tick;
        startIntakeTasksPolling("/new");
        stop();
        queued();
        assertEqual(calls, 0);
        tick();
        assertEqual(calls, 1);
      } finally { detach(); }
      assertEqual(clears, 2);
    } finally {
      stop();
      restore();
      Object.assign(globalThis, originals);
    }
  });

  it("skips scheduled and intake task polls during their initial reads", async () => {
    const restore = installIntakeFixture();
    const originals = { setInterval: globalThis.setInterval, clearInterval: globalThis.clearInterval, fetch: globalThis.fetch };
    const ticks: Array<() => void> = [];
    let requests = 0;
    let finish!: () => void;
    const pending = new Promise<void>((resolve) => { finish = resolve; });
    Object.assign(globalThis, {
      setInterval: (callback: () => void) => ticks.push(callback),
      clearInterval: () => {},
      fetch: async (url: string) => {
        requests++;
        await pending;
        return Response.json(url.includes("/intake/tasks") ? { tasks: [] } : []);
      },
    });
    const stopSchedules = startSchedulesPolling();
    const stopIntake = startIntakeTasksPolling("/repo");
    const initial = Promise.all([loadSchedules(), loadIntakeTasks("/repo")]);
    try {
      for (const tick of ticks) tick();
      assertEqual(requests, 2);
    } finally {
      finish();
      stopSchedules();
      stopIntake();
      Object.assign(globalThis, originals);
      await initial;
      resetIntakeState();
      restore();
    }
  });
});
