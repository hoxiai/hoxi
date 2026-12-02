// web/src/components/layout/session-time-helpers.ts
import { createSignal } from "solid-js";
import { t } from "../../i18n";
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

const ONE_DAY_MS = 24 * 60 * 60 * 1000;

function pad2(value: number): string {
  return String(value).padStart(2, "0");
}

/**
 * Formats a sidebar session timestamp: displays only `HH:mm` within 1 day,
 * and includes the date (`MM-DD HH:mm`, or `YYYY-MM-DD HH:mm` across years)
 * only when more than 1 day away.
 */
export function formatSessionNavTime(ts?: number, now = Date.now()): string {
  const actualMs = normalizeTimestampMs(ts);
  if (actualMs <= 0) return "";
  const date = new Date(actualMs);
  if (Number.isNaN(date.getTime()) || date.getFullYear() < 2000) return "";
  const refMs = normalizeTimestampMs(now) || Date.now();
  if (Math.abs(refMs - actualMs) > ONE_DAY_MS) {
    return formatSimpleDateTime(actualMs, refMs);
  }
  return `${pad2(date.getHours())}:${pad2(date.getMinutes())}`;
}

let sharedNowSignal: (() => number) | null = null;

export function useNowTicker(intervalMs = 300_000): () => number {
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

export function formatCompactRelativeTime(ts: number, now = Date.now()): string {
  const actualTs = normalizeTimestampMs(ts);
  if (actualTs <= 0) return "";
  const diff = Math.max(0, now - actualTs);
  const sec = Math.floor(diff / 1000);
  if (sec < 60) return t("leftNav.timeNow") || "now";
  const min = Math.floor(sec / 60);
  if (min < 60) return `${min}m`;
  const hr = Math.floor(min / 60);
  if (hr < 24) return `${hr}h`;
  const day = Math.floor(hr / 24);
  if (day < 7) return `${day}d`;
  const week = Math.floor(day / 7);
  if (week < 5) return `${week}w`;
  const month = Math.floor(day / 30);
  if (month < 12) return `${month}mo`;
  const yr = Math.floor(day / 365);
  return `${yr}y`;
}

export function formatExactTime(ts: number): string {
  return formatExactDateTime(ts);
}
