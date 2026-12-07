// web/src/components/layout/session-time-helpers.ts
import { createEffect, createSignal, onCleanup, type Accessor } from "solid-js";
import { formatExactDateTime, formatSimpleDateTime } from "../../i18n/format";
import {
  formatFullDateTime,
  formatSubmittedTime,
  formatTimestampISO,
  normalizeTimestampMs,
} from "../../store/workspace";

export {
  formatFullDateTime,
  formatSimpleDateTime,
  formatSubmittedTime,
  formatTimestampISO,
  normalizeTimestampMs,
};

const NOW_TICK_MS = 300_000;
let sharedNowSignal: (() => number) | null = null;

export function useNowTicker(intervalMs = NOW_TICK_MS): () => number {
  if (sharedNowSignal) return sharedNowSignal;
  const [now, setNow] = createSignal(Date.now());
  if (typeof window !== "undefined") {
    let timer: ReturnType<typeof setInterval> | null = null;
    const start = () => {
      if (timer !== null) return;
      timer = setInterval(() => {
        if (typeof document !== "undefined" && document.hidden) return;
        setNow(Date.now());
      }, intervalMs);
    };
    const stop = () => {
      if (timer !== null) {
        clearInterval(timer);
        timer = null;
      }
    };
    if (typeof document === "undefined" || !document.hidden) {
      start();
    }
    if (typeof document !== "undefined" && typeof document.addEventListener === "function") {
      document.addEventListener("visibilitychange", () => {
        if (document.hidden) {
          stop();
        } else {
          setNow(Date.now());
          start();
        }
      });
    }
  }
  sharedNowSignal = now;
  return now;
}

const DAY_MS = 86_400_000;
const SESSION_NAV_TIME_UNITS = [
  [1_000, "s"],
  [60_000, "m"],
  [3_600_000, "h"],
  [DAY_MS, "d"],
  [7 * DAY_MS, "w"],
  [30 * DAY_MS, "mo"],
  [365 * DAY_MS, "y"],
] as const;

export function sessionNavTime(ts?: number, now = Date.now()) {
  const timestamp = normalizeTimestampMs(ts);
  if (!(new Date(timestamp).getFullYear() >= 2000)) {
    return { text: "", refreshInMs: Infinity };
  }
  const ref = normalizeTimestampMs(now) || Date.now();
  const elapsed = Math.max(0, ref - timestamp);
  let index = 0;
  while (index + 1 < SESSION_NAV_TIME_UNITS.length && elapsed >= SESSION_NAV_TIME_UNITS[index + 1][0]) {
    index++;
  }
  const [unitMs, suffix] = SESSION_NAV_TIME_UNITS[index];
  const value = Math.floor(elapsed / unitMs);
  const next = Math.min((value + 1) * unitMs, SESSION_NAV_TIME_UNITS[index + 1]?.[0] ?? Infinity);
  return { text: `${value}${suffix}`, refreshInMs: timestamp + next - ref };
}

/** Keep short labels current without speeding up the clock that also drives list grouping. */
export function useSessionNavTime(timestamp: Accessor<number>): Accessor<string> {
  const nowTick = useNowTicker();
  const [text, setText] = createSignal("");
  createEffect(() => {
    const ts = timestamp();
    if (!ts) {
      setText("");
      return;
    }
    nowTick(); // Also refreshes immediately when the document becomes visible again.
    let timer: ReturnType<typeof setTimeout> | undefined;
    const refresh = () => {
      const label = sessionNavTime(ts);
      setText(label.text);
      if (label.refreshInMs < NOW_TICK_MS && typeof document !== "undefined" && !document.hidden) {
        timer = setTimeout(refresh, label.refreshInMs);
      }
    };
    refresh();
    onCleanup(() => clearTimeout(timer));
  });
  return text;
}

export function formatExactTime(ts: number): string {
  return formatExactDateTime(ts);
}
