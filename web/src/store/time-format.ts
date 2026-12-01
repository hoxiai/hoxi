// web/src/store/time-format.ts

export function normalizeTimestampMs(ts?: number): number {
  if (!ts || !Number.isFinite(ts) || ts <= 0) return 0;
  return ts < 1e11 ? ts * 1000 : ts;
}

function pad2(n: number): string {
  return String(n).padStart(2, "0");
}

function toValidDate(ts?: number): Date | null {
  const actualTs = normalizeTimestampMs(ts);
  if (actualTs <= 0) return null;
  const d = new Date(actualTs);
  if (Number.isNaN(d.getTime()) || d.getFullYear() < 2000) return null;
  return d;
}

export function formatSubmittedTime(ts?: number, now = Date.now()): string {
  const d = toValidDate(ts);
  if (!d) return "";
  const ref = new Date(normalizeTimestampMs(now) || Date.now());
  const mo = pad2(d.getMonth() + 1);
  const da = pad2(d.getDate());
  const hh = pad2(d.getHours());
  const mm = pad2(d.getMinutes());
  if (d.getFullYear() !== ref.getFullYear()) {
    return `${d.getFullYear()}-${mo}-${da} ${hh}:${mm}`;
  }
  return `${mo}-${da} ${hh}:${mm}`;
}

export function formatFullDateTime(ts?: number): string {
  const d = toValidDate(ts);
  if (!d) return "";
  const yyyy = d.getFullYear();
  const mo = pad2(d.getMonth() + 1);
  const da = pad2(d.getDate());
  const hh = pad2(d.getHours());
  const mm = pad2(d.getMinutes());
  const ss = pad2(d.getSeconds());
  return `${yyyy}-${mo}-${da} ${hh}:${mm}:${ss}`;
}

export function formatTimestampISO(ts?: number): string | undefined {
  const d = toValidDate(ts);
  return d ? d.toISOString() : undefined;
}
