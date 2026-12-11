// web/src/store/orchestration-polling.ts
// Shared ref-counted convoy plan poller and reconnect resync helper.
// Components subscribe by plan ID instead of managing independent timers.
import { untrack } from "solid-js";
import type { ConvoyPlan } from "../services/orchestration-api";
import {
  isConvoyPlanEvicted,
  isConvoyPlanSettled,
  listCachedConvoyPlans,
  pollConvoyPlan,
  recordSessionConvoyPlan,
} from "./orchestration";

const CONVOY_POLL_INTERVAL_MS = 1500;

interface ActiveConvoyPoll {
  refs: number;
  timer?: ReturnType<typeof setInterval>;
  inFlight: boolean;
  listeners: Set<(plan: ConvoyPlan) => void>;
  ownerSessionIDs: Set<string>;
}

const activeConvoyPolls = new Map<string, ActiveConvoyPoll>();

function stopPollTimer(id: string, entry: ActiveConvoyPoll): void {
  if (entry.timer !== undefined) {
    clearInterval(entry.timer);
    entry.timer = undefined;
  }
  if (entry.refs <= 0 && !entry.inFlight) {
    activeConvoyPolls.delete(id);
  }
}

function ensurePollInterval(id: string, entry: ActiveConvoyPoll): void {
  if (entry.refs <= 0 || entry.timer !== undefined || untrack(() => isConvoyPlanEvicted(id))) return;
  entry.timer = setInterval(() => {
    if (entry.refs <= 0 || isConvoyPlanEvicted(id)) {
      stopPollTimer(id, entry);
      return;
    }
    if (entry.inFlight) return;
    entry.inFlight = true;
    void (async () => {
      try {
        const next = await pollConvoyPlan(id);
        if (entry.refs <= 0) return;
        const owner = (next.parentSessionID || "").trim();
        if (owner) {
          recordSessionConvoyPlan(owner, next);
        } else {
          for (const sid of entry.ownerSessionIDs) {
            recordSessionConvoyPlan(sid, next);
          }
        }
        for (const listener of Array.from(entry.listeners)) {
          listener(next);
        }
        if (isConvoyPlanSettled(next)) {
          stopPollTimer(id, entry);
        }
      } catch {
        if (entry.refs <= 0 || isConvoyPlanEvicted(id)) {
          stopPollTimer(id, entry);
        }
      } finally {
        entry.inFlight = false;
        if (entry.refs <= 0) {
          stopPollTimer(id, entry);
        }
      }
    })();
  }, CONVOY_POLL_INTERVAL_MS);
}

export function subscribeConvoyPlanPolling(
  planID: string,
  options?: {
    ownerSessionID?: string | null;
    onUpdate?: (plan: ConvoyPlan) => void;
  }
): () => void {
  const id = (planID || "").trim();
  if (!id) return () => {};
  let entry = activeConvoyPolls.get(id);
  if (!entry) {
    entry = {
      refs: 0,
      inFlight: false,
      listeners: new Set(),
      ownerSessionIDs: new Set(),
    };
    activeConvoyPolls.set(id, entry);
  }
  entry.refs++;
  const owner = (options?.ownerSessionID || "").trim();
  if (owner) entry.ownerSessionIDs.add(owner);
  if (options?.onUpdate) entry.listeners.add(options.onUpdate);
  ensurePollInterval(id, entry);

  let unsubscribed = false;
  return () => {
    if (unsubscribed) return;
    unsubscribed = true;
    if (options?.onUpdate) entry!.listeners.delete(options.onUpdate);
    entry!.refs = Math.max(0, entry!.refs - 1);
    if (entry!.refs === 0) {
      stopPollTimer(id, entry!);
    }
  };
}

/**
 * Refreshes every non-settled cached convoy plan after an SSE reconnect so open
 * modals, inline cards, and the composer shelf recover missed transitions.
 */
export async function refreshActiveConvoyPlans(): Promise<void> {
  const active = listCachedConvoyPlans().filter((p) => !isConvoyPlanSettled(p));
  if (active.length === 0) return;
  await Promise.allSettled(
    active.map(async (p) => {
      const next = await pollConvoyPlan(p.id);
      const owner = (next.parentSessionID || p.parentSessionID || "").trim();
      if (owner) recordSessionConvoyPlan(owner, next);
    })
  );
}
