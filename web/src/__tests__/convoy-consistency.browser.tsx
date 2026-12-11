import { render } from "solid-js/web";
import ConvoyModal from "../components/orchestration/ConvoyModal";
import {
  getCachedConvoyPlan, getSessionSpawnedConvoyPlans, handleSessionUpsertedEvent, initialSessionAI,
  pollConvoyPlan, reloadSessionAIOriginsFromStorage, resolveConvoyModelForSession, SESSION_AI_KEY,
  SESSION_AI_ORIGIN_KEY, setWorkspace, updateSessionAI, workspace,
} from "../store/workspace";
import { reconcile, unwrap } from "solid-js/store";
import { assertDeepEqual, assertEqual, assertTrue } from "./test-harness";

const tick = () => new Promise<void>(resolve => setTimeout(resolve, 20));

export async function runBrowserTest(): Promise<string[]> {
  const saved = structuredClone(unwrap(workspace));
  const originalFetch = window.fetch, oldSet = window.setInterval, oldClear = window.clearInterval;
  const savedAI = localStorage.getItem(SESSION_AI_KEY), savedOrigins = localStorage.getItem(SESSION_AI_ORIGIN_KEY);
  const host = document.createElement("div");
  document.body.append(host);
  const timers = new Map<number, () => void>();
  let seq = -1, reads = 0;
  let settle!: (response: Response) => void;
  let dispose: (() => void) | undefined;
  try {
    const sid = "ses_consistency_background";
    setWorkspace({ activeSessionID: "ses_other", rootDir: "/project-A", activeProjectID: "A" });
    // Real upgrade input: older releases saved defaults and user picks with the same shape.
    localStorage.setItem(SESSION_AI_KEY, JSON.stringify({
      [sid]: { agent: "build", effort: "", model: { providerID: "A", modelID: "A1" } },
    }));
    localStorage.removeItem(SESSION_AI_ORIGIN_KEY);
    setWorkspace("aiBySession", reconcile(initialSessionAI()));
    reloadSessionAIOriginsFromStorage();
    assertDeepEqual(resolveConvoyModelForSession(sid), {}, "unknown legacy background model delegates to parent");
    handleSessionUpsertedEvent({ id: sid, title: sid, directory: "/B", projectID: "B", time: { created: 1, updated: 3 },
      providerID: "B", modelID: "B2" });
    assertEqual(resolveConvoyModelForSession(sid).model, "B2");
    updateSessionAI({ model: { providerID: "local", modelID: "picked" } }, sid);
    setWorkspace("aiBySession", reconcile(initialSessionAI()));
    reloadSessionAIOriginsFromStorage();
    assertEqual(resolveConvoyModelForSession(sid).model, "picked");

    const plan = { id: "plan_consistency_modal", parentSessionID: sid, title: "Visible plan under test", directory: "/B",
      concurrency: 1, status: "running", updatedAt: 4, createdAt: 1,
      tasks: [{ id: "t", prompt: "Review", status: "running" }] };
    window.fetch = async input => {
      const path = new URL(input instanceof Request ? input.url : String(input), location.href).pathname;
      if (path.endsWith("/orchestration/plans")) return Response.json([plan]);
      if (path.endsWith("/" + plan.id)) {
        reads++;
        return new Promise<Response>(r => { settle = r; });
      }
      return Response.json([]);
    };
    window.setInterval = ((fn: TimerHandler, ms?: number, ...args: unknown[]) => {
      if (typeof fn === "function" && ms === 1500) { timers.set(--seq, () => fn(...args)); return seq; }
      return oldSet(fn, ms, ...args);
    }) as typeof window.setInterval;
    window.clearInterval = (id?: number) => { if (id !== undefined && timers.delete(id)) return; oldClear(id); };
    dispose = render(() => <ConvoyModal open directory="/B" onClose={() => {}} />, host);
    await tick();
    assertTrue(timers.size === 1 && !host.querySelector("textarea"), "modal selected the running plan");
    const poll = () => Array.from(timers.values()).forEach(fn => fn());
    poll(); poll(); poll();
    const shared = pollConvoyPlan(plan.id).catch(() => null);
    assertEqual(reads, 1, "observers do not starve an in-flight status read");
    settle(Response.json({ error: "pruned" }, { status: 404 }));
    await shared; await tick(); poll();
    assertTrue(Boolean(host.querySelector("textarea")), "modal returned to the composer");
    assertEqual(host.textContent!.includes(plan.title), false, "404 removes the current plan and its history row");
    assertEqual(reads, 1, "polling stops after 404");
    assertEqual(getCachedConvoyPlan(plan.id), undefined);
    assertEqual(getSessionSpawnedConvoyPlans(sid).length, 0);
    return ["Legacy migration, explicit model persistence, overlapping polling and modal 404 verified"];
  } finally {
    dispose?.(); host.remove(); window.fetch = originalFetch; window.setInterval = oldSet; window.clearInterval = oldClear;
    for (const [key, val] of [[SESSION_AI_KEY, savedAI], [SESSION_AI_ORIGIN_KEY, savedOrigins]] as const) {
      if (val === null) localStorage.removeItem(key); else localStorage.setItem(key, val);
    }
    setWorkspace(reconcile(saved));
    reloadSessionAIOriginsFromStorage();
  }
}
