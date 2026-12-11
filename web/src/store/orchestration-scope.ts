// web/src/store/orchestration-scope.ts

export interface SubtaskSpawnScope {
  directory?: string;
  targetPaths?: string[];
}

export interface ParsedSubtaskSpawnArgs extends SubtaskSpawnScope {
  prompt: string;
  invalidOption?: boolean;
}

export function parseConvoyTargetPaths(raw: string): string[] {
  if (!raw || !raw.trim()) return [];
  const out: string[] = [];
  const seen = new Set<string>();
  for (const piece of raw.split(/[\n,;，；、]/)) {
    const clean = piece.trim();
    if (!clean || seen.has(clean)) continue;
    seen.add(clean);
    out.push(clean);
    if (out.length >= 64) break;
  }
  return out;
}

export function formatConvoyTargetPaths(paths?: readonly string[]): string {
  if (!paths || paths.length === 0) return "";
  return paths.map((p) => p.trim()).filter(Boolean).join(", ");
}

export function formatConvoyScopeSummary(
  directory?: string,
  targetPaths?: readonly string[] | string
): string {
  const dir = (directory ?? "").trim();
  const paths =
    typeof targetPaths === "string"
      ? parseConvoyTargetPaths(targetPaths)
      : (targetPaths ?? []).map((p) => p.trim()).filter(Boolean);
  if (dir && paths.length > 0) return `${dir} · ${paths.join(", ")}`;
  if (dir) return dir;
  return paths.join(", ");
}

function readNextShellToken(
  input: string,
  start: number
): { value: string; next: number; startsQuoted: boolean; unclosed: boolean } | null {
  let i = start;
  while (i < input.length && /\s/.test(input[i])) i++;
  if (i >= input.length) return null;
  let value = "";
  let quote = "";
  const startsQuoted = input[i] === '"' || input[i] === "'";
  while (i < input.length) {
    const ch = input[i];
    if (quote) {
      if (ch === "\\" && quote === '"' && i + 1 < input.length) {
        value += input[i + 1];
        i += 2;
        continue;
      }
      if (ch === quote) {
        quote = "";
        i++;
        continue;
      }
      value += ch;
      i++;
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
      i++;
      continue;
    }
    if (/\s/.test(ch)) break;
    value += ch;
    i++;
  }
  return { value, next: i, startsQuoted, unclosed: quote !== "" };
}

function stripOuterQuotes(value: string): string {
  if (
    value.length >= 2 &&
    ((value.startsWith('"') && value.endsWith('"')) ||
      (value.startsWith("'") && value.endsWith("'")))
  ) {
    return value.slice(1, -1);
  }
  return value;
}

export function parseSubtaskSpawnArgs(raw: string): ParsedSubtaskSpawnArgs {
  let pos = 0;
  let directory = "";
  const targetPaths: string[] = [];
  const seenTargets = new Set<string>();

  const pushTargets = (rawValue: string): boolean => {
    const parsed = parseConvoyTargetPaths(stripOuterQuotes(rawValue));
    if (parsed.length === 0) return false;
    for (const p of parsed) {
      if (targetPaths.length >= 64) break;
      if (seenTargets.has(p)) continue;
      seenTargets.add(p);
      targetPaths.push(p);
    }
    return true;
  };

  while (pos < raw.length) {
    while (pos < raw.length && /\s/.test(raw[pos])) pos++;
    if (pos >= raw.length) break;
    const tokStart = pos;
    const tok = readNextShellToken(raw, pos);
    if (!tok) break;
    if (tok.startsQuoted) {
      pos = tokStart;
      break;
    }
    if (tok.value === "--") {
      pos = tok.next;
      break;
    }
    const lower = tok.value.toLowerCase();
    const eqIdx = lower.indexOf("=");
    if (eqIdx > 0) {
      const flag = lower.slice(0, eqIdx);
      const val = stripOuterQuotes(tok.value.slice(eqIdx + 1)).trim();
      if (flag === "--dir" || flag === "--directory") {
        if (tok.unclosed || !val) return { prompt: "", invalidOption: true };
        directory = val;
        pos = tok.next;
        continue;
      }
      if (flag === "--target" || flag === "--targets" || flag === "--path") {
        if (tok.unclosed || !pushTargets(val)) return { prompt: "", invalidOption: true };
        pos = tok.next;
        continue;
      }
      pos = tokStart;
      break;
    }
    if (lower === "--dir" || lower === "--directory") {
      const valTok = readNextShellToken(raw, tok.next);
      if (!valTok || valTok.unclosed || !valTok.value.trim()) {
        return { prompt: "", invalidOption: true };
      }
      directory = valTok.value.trim();
      pos = valTok.next;
      continue;
    }
    if (lower === "--target" || lower === "--targets" || lower === "--path") {
      const valTok = readNextShellToken(raw, tok.next);
      if (!valTok || valTok.unclosed || !pushTargets(valTok.value)) {
        return { prompt: "", invalidOption: true };
      }
      pos = valTok.next;
      continue;
    }
    pos = tokStart;
    break;
  }

  return {
    prompt: raw.slice(pos).trim(),
    ...(directory ? { directory } : {}),
    ...(targetPaths.length > 0 ? { targetPaths } : {}),
  };
}
