// Literal data-argument masking for jq filter expressions and strictly
// read-only sqlite3 SQL queries. Mirrors internal/runner/shellpolicy/query_data_args.go.

const JQ_SHORT_SWITCHES = "crsneaSMCRj0b";
const JQ_LONG_SWITCHES = new Set([
  "--compact-output", "--raw-output", "--raw-output0", "--slurp",
  "--null-input", "--exit-status", "--ascii-output", "--sort-keys",
  "--monochrome-output", "--color-output", "--raw-input", "--join-output",
  "--unbuffered", "--seq", "--stream", "--stream-errors", "--tab",
  "--raw-string",
]);
const JQ_ONE_VALUE_FLAGS = new Set(["--indent"]);
const JQ_TWO_VALUE_FLAGS = new Set(["--arg", "--argjson", "--slurpfile", "--rawfile", "--argfile"]);
const JQ_UNSAFE_FILTER_RE = /(?:^|[^.\w$])env\b|\$env\b|\b(?:import|include)\b/i;

const SQLITE_SAFE_SWITCHES = new Set([
  "-readonly", "-header", "-noheader", "-column", "-csv", "-json",
  "-line", "-list", "-markdown", "-table", "-box", "-tabs", "-html",
  "-ascii", "-quote", "-batch", "-bail", "-safe",
]);
const SQLITE_ONE_VALUE_FLAGS = new Set(["-separator", "-nullvalue", "-newline"]);
const SQLITE_READONLY_PREFIX_RE = /^(?:select\b|with\b|explain\s+(?:query\s+plan\s+)?select\b|pragma\s+(?:table_info|table_xinfo|index_list|index_info|index_xinfo|foreign_key_list|table_list|database_list)\b)/i;
const SQLITE_UNSAFE_SQL_RE = /\b(?:delete|drop|insert|update|alter|vacuum|attach|detach|upsert|create|replace|reindex|pragma\s+\w+\s*=|load_extension|readfile|writefile|edit|fsdir|zipfile|fts3_tokenizer)\b/i;
const STANDALONE_REDIR_OP_RE = /^(?:\d*|&)(?:>>?|<<?|<&|>&|<>)$/;

function skipRedirToken(seg, i) {
  const w = seg[i].value;
  if (!/[<>]/.test(w) || seg[i].literal) return null;
  return STANDALONE_REDIR_OP_RE.test(w) && i + 1 < seg.length ? i + 1 : i;
}

export function jqDataArguments(seg, appendWholeWordMask) {
  let filterIdx = -1;
  let afterDoubleDash = false;
  for (let i = 1; i < seg.length; i++) {
    const nextI = skipRedirToken(seg, i);
    if (nextI !== null) {
      i = nextI;
      continue;
    }
    const w = seg[i].value;
    if (!afterDoubleDash && w === "--" && seg[i].literal) {
      afterDoubleDash = true;
      continue;
    }
    if (!afterDoubleDash && w.startsWith("-") && w !== "-") {
      if (!seg[i].literal) return [];
      if (
        w === "-f" || w === "--from-file" || w.startsWith("--from-file=") ||
        w === "-L" || w === "--library-path" || w.startsWith("--library-path=")
      ) {
        return [];
      }
      if (JQ_LONG_SWITCHES.has(w)) continue;
      const eq = w.indexOf("=");
      const flag = eq >= 0 ? w.slice(0, eq) : w;
      if (JQ_ONE_VALUE_FLAGS.has(flag)) {
        if (eq < 0) {
          i++;
          if (i >= seg.length || !seg[i].literal) return [];
        }
        continue;
      }
      if (JQ_TWO_VALUE_FLAGS.has(w)) {
        if (i + 2 >= seg.length) return [];
        i += 2;
        continue;
      }
      if (!w.startsWith("--") && w.length > 1) {
        let allKnown = true;
        for (let j = 1; j < w.length; j++) {
          if (!JQ_SHORT_SWITCHES.includes(w[j])) {
            allKnown = false;
            break;
          }
        }
        if (allKnown) continue;
      }
      return [];
    }
    if (filterIdx < 0) filterIdx = i;
  }
  if (filterIdx < 0 || !seg[filterIdx].literal || JQ_UNSAFE_FILTER_RE.test(seg[filterIdx].value)) {
    return [];
  }
  const out = [];
  appendWholeWordMask(out, seg, filterIdx);
  return out;
}

export function sqliteReadOnlyQueryArguments(seg, appendWholeWordMask) {
  const pos = [];
  let afterDoubleDash = false;
  for (let i = 1; i < seg.length; i++) {
    const nextI = skipRedirToken(seg, i);
    if (nextI !== null) {
      i = nextI;
      continue;
    }
    const w = seg[i].value;
    if (!afterDoubleDash && w === "--" && seg[i].literal) {
      afterDoubleDash = true;
      continue;
    }
    if (!afterDoubleDash && w.startsWith("-") && w !== "-") {
      if (!seg[i].literal) return [];
      if (SQLITE_SAFE_SWITCHES.has(w)) continue;
      const eq = w.indexOf("=");
      const flag = eq >= 0 ? w.slice(0, eq) : w;
      if (SQLITE_ONE_VALUE_FLAGS.has(flag)) {
        if (eq < 0) {
          i++;
          if (i >= seg.length || !seg[i].literal) return [];
        }
        continue;
      }
      return [];
    }
    pos.push(i);
  }
  if (pos.length !== 2) return [];
  const sqlIdx = pos[1];
  if (!seg[sqlIdx].literal || !isSafeReadOnlySQLiteArg(seg[sqlIdx].value)) return [];
  const out = [];
  appendWholeWordMask(out, seg, sqlIdx);
  return out;
}

function isSafeReadOnlySQLiteArg(raw) {
  const s = String(raw ?? "");
  if (s.includes("\r")) return false;
  const trimmed = s.trim();
  if (!trimmed || trimmed.includes("--") || trimmed.includes("/*")) return false;
  for (const line of trimmed.split("\n")) {
    if (line.trim().startsWith(".")) return false;
  }
  const body = trimmed.replace(/;$/, "").trim();
  if (!body || body.includes(";")) return false;
  return SQLITE_READONLY_PREFIX_RE.test(body) && !SQLITE_UNSAFE_SQL_RE.test(body);
}
