// Literal constant propagation, literal for-loop expansion and value-class
// $(...) substitutions. The rewritten text is only a judgment form. Mirrors
// internal/runner/opaque_constants.go and opaque_expand.go.
import { DATA_ARG_INTERPRETERS } from "./command-data-args.js";
import { isSecretPath } from "./external-path-risk.js";
import { unwrapCommandPrefixes as unwrapPrefixes } from "./command-wrappers.js";
import {
  commandRebindsTMPDIR,
  constEscapesAndChain,
  constSegmentsHaveSecret,
  containsMktempPlaceholder,
  isFilterFlagBraceList,
  isHarmlessSet,
  isPathBraceList,
  isSafeMktempSegment,
  isValueClassChecksum,
  isValueClassGofmt,
  isValueClassRealpath,
  isValueClassXcrun,
  mktempPlaceholderPath,
  mktempWordSuffixIsSafe,
  parseSafeMktempTrapSegment,
} from "./shell-idioms.js";
import { containsFor, expandLiteralForLoops, forLoopRanges, isLoopPathTransformValueSub, isSafeCurlOutputTarget, isValueClassCurl, isValueClassSystem, isValueClassWc, normalizeNumericForHeaders } from "./shell-loops.js";

export { isHarmlessSet };

export const CMD_SUBST_VAR = "__hoxi_cmdsub__";
export const MAX_SUBSHELL_DEPTH = 2;
const SHELL_VAR_NAME_RE = /^[A-Za-z_][A-Za-z0-9_]*$/;
const PIPESTATUS_SUBSCRIPT_RE = /^(?:pipestatus|PIPESTATUS)\[\d+\]$/;
const GIT_AT_BRACE_RE = /^[A-Za-z0-9_]+$/;
const GIT_PEEL_BRACE_RE = /^(?:commit|tree|blob|tag|object)$/;
const PATH_PREPEND_EXPORT_RE = /^export[ \t]+PATH=("?)([A-Za-z0-9_./:$~{}-]+)("?)$/;
const PARAM_SENSITIVE = new Set(["git", "find", "rm", "rmdir", "unlink", "curl", "wget", "cp", "mv"]);
const LOOP_VAR_REBINDERS = new Set(["declare", "local", "typeset", "readonly", "mapfile", "readarray", "let", "unset", "export"]);
const SHELL_KEYWORDS = new Set(["while", "until", "do", "done", "if", "then", "else", "elif", "fi", "!"]);

export const HARMLESS_ENV_VARS = new Set(["HOME", "PATH", "PWD", "OLDPWD", "USER", "LOGNAME", "SHELL", "TMPDIR", "LANG",
  "TERM", "GOPATH", "GOROOT", "GOBIN", "GOCACHE", "GOMODCACHE", "CARGO_HOME", "PNPM_HOME",
  "JAVA_HOME", "ANDROID_HOME", "ANDROID_SDK_ROOT", "PUB_CACHE", "FLUTTER_ROOT", "NODE_PATH",
  "HOMEBREW_PREFIX", "NVM_DIR", "VOLTA_HOME", "RUSTUP_HOME", "VIRTUAL_ENV", "CONDA_PREFIX", "XDG_CACHE_HOME", "?", "!", "pipestatus", "PIPESTATUS"]);

export function braceVarName(body) {
  if (SHELL_VAR_NAME_RE.test(body)) return body;
  if (PIPESTATUS_SUBSCRIPT_RE.test(body)) return "pipestatus";
  return "";
}

export function skipSafeBraceSpan(s, i) {
  if (i <= 0 || i + 1 >= s.length || s[i] !== "{") return -1;
  const end = s.indexOf("}", i + 1);
  if (end <= i + 1) return -1;
  const body = s.slice(i + 1, end);
  if (s[i - 1] === "$") return braceVarName(body) ? end : -1;
  if (s[i - 1] === "@" && GIT_AT_BRACE_RE.test(body)) return end;
  if (s[i - 1] === "^" && GIT_PEEL_BRACE_RE.test(body)) return end; // `v1^{commit}` peels a git ref
  return isFilterFlagBraceList(s, i, end) || isPathBraceList(s, i, end) ? end : -1;
}

export const READ_ONLY_DATA_TOOLS = new Set(["rg", "grep", "egrep", "fgrep", "cat", "head", "tail", "wc", "ls", "stat",
  "file", "echo", "printf", "diff", "cmp", "sort", "uniq", "jq", "test", "[", "basename",
  "dirname", "realpath", "readlink", "which", "whereis", "true", "false", ":", "exit", "return", "break", "continue",
  "lsof", "ps", "du", "df", "cut", "tr", "nl", "column", "shasum", "sha256sum", "md5", "xxd", "od", "sleep"]);

export const VALUE_ONLY_TOOLS = new Set(["echo", "printf", "test", "[", "basename", "dirname", "true", "false", ":", "exit", "return", "break", "continue"]);

const isBoundary = (c) => " \t\r\n;&|()<>".includes(c);
const baseName = (w) => (w.includes("/") ? w.slice(w.lastIndexOf("/") + 1) : w);

let judge = {
  opaqueCore: () => true,
  isSecret: () => false,
  isProtected: () => false,
  shellWords: null,
};

export function setLiteralJudge(partial) {
  judge = { ...judge, ...partial };
}

export function getLiteralJudge() {
  return judge;
}

export function acceptsValueClassArg(base) {
  if (PARAM_SENSITIVE.has(base) || DATA_ARG_INTERPRETERS.has(base)) return false;
  return READ_ONLY_DATA_TOOLS.has(base) || base === "mkdir" || base === "swiftc";
}

export function processSubstitutionEnd(s, start) {
  let quote = "";
  for (let i = start; i < s.length; i++) {
    const c = s[i];
    if (quote === "'") {
      if (c === "'") quote = "";
    } else if (quote === '"') {
      if (c === "\\") i++;
      else if (c === '"') quote = "";
    } else if (c === "\\") i++;
    else if (c === "'" || c === '"') quote = c;
    else if (c === "(") return -1;
    else if (c === ")") return i;
  }
  return -1;
}

export function findSubshellSpans(s) {
  const spans = [];
  let quote = "";
  let depth = 0;
  let start = -1;
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (quote === "'") {
      if (c === "'") quote = "";
      continue;
    }
    if (c === "\\" && quote !== "'" && i + 1 < s.length) {
      i++;
      continue;
    }
    if (quote === '"') {
      if (c === '"') quote = "";
      else if (c === "$" && s[i + 1] === "(") {
        const end = processSubstitutionEnd(s, i + 2);
        if (end < 0) return null;
        i = end;
      }
      continue;
    }
    if (c === "'" || c === '"') {
      quote = c;
      continue;
    }
    if (c === "$" && s[i + 1] === "(") {
      const end = processSubstitutionEnd(s, i + 2);
      if (end < 0) return null;
      i = end;
      continue;
    }
    if (c === "<" && s[i + 1] === "(" && (i === 0 || isBoundary(s[i - 1]))) {
      const end = processSubstitutionEnd(s, i + 2);
      if (end < 0) return null;
      i = end;
      continue;
    }
    if (c === "(") {
      if (depth === 0) start = i;
      depth++;
    } else if (c === ")") {
      if (depth === 0) return null;
      depth--;
      if (depth === 0 && start >= 0) {
        spans.push([start, i]);
        start = -1;
      }
    }
  }
  if (quote || depth !== 0) return null;
  return spans;
}

export function eraseSubshells(s) {
  const spans = findSubshellSpans(s);
  if (!spans || spans.length === 0) return s;
  let out = "";
  let prev = 0;
  for (const [start, end] of spans) {
    out += s.slice(prev, start) + ":";
    prev = end + 1;
  }
  return out + s.slice(prev);
}

function wordAt(s, i, word) {
  if (s.slice(i, i + word.length) !== word) return false;
  if (i > 0 && !isBoundary(s[i - 1])) return false;
  return i + word.length === s.length || isBoundary(s[i + word.length]);
}

export function shellExpansionNames(s) {
  const names = [];
  let quote = "";
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (quote === "'") {
      if (c === "'") quote = "";
      continue;
    }
    if (c === "\\") {
      i++;
      continue;
    }
    if (c === '"') {
      quote = quote === '"' ? "" : '"';
      continue;
    }
    if (c === "'" && !quote) {
      quote = "'";
      continue;
    }
    if (c !== "$" || i + 1 >= s.length) continue;
    const next = s[i + 1];
    if (next === "{") {
      const end = s.indexOf("}", i + 2);
      const name = end < 0 ? "" : braceVarName(s.slice(i + 2, end));
      if (!name) return null;
      names.push(name);
      i = end;
    } else if (/[A-Za-z_]/.test(next)) {
      let k = i + 1;
      while (k < s.length && /[A-Za-z0-9_]/.test(s[k])) k++;
      names.push(s.slice(i + 1, k));
      i = k - 1;
    } else if (next === "?" || next === "!") {
      names.push(next);
      i++;
    } else if (/[0-9_('"@*#$-]/.test(next) && !(quote === '"' && next === '"')) return null;
  }
  return names;
}

export function wordExpansionNames(word) {
  const names = [];
  for (let i = 0; i < word.length; i++) {
    if (word[i] !== "$" || i + 1 >= word.length) continue;
    const next = word[i + 1];
    if (next === "{") {
      const end = word.indexOf("}", i + 2);
      const name = end < 0 ? "" : braceVarName(word.slice(i + 2, end));
      if (!name) return null;
      names.push(name);
      i = end;
    } else if (/[A-Za-z_]/.test(next)) {
      let k = i + 1;
      while (k < word.length && /[A-Za-z0-9_]/.test(word[k])) k++;
      names.push(word.slice(i + 1, k));
      i = k - 1;
    } else if (next === "?" || next === "!") {
      names.push(next);
      i++;
    } else return null;
  }
  return names;
}

export function splitConstSegments(command) {
  const segs = [];
  let quote = "";
  let segStart = 0;
  let before = "";
  const flush = (at, next) => {
    if (command.slice(segStart, at).trim()) segs.push({ start: segStart, end: at, before, next });
    segStart = at;
    before = next;
  };
  for (let i = 0; i < command.length; i++) {
    const c = command[i];
    const next = i + 1 < command.length ? command[i + 1] : "";
    if (quote === "'") {
      if (c === "'") quote = "";
      continue;
    }
    if (c === "\\" && i + 1 < command.length) {
      i++;
      continue;
    }
    if (quote === '"') {
      if (c === '"') quote = "";
      else if (c === "$" && next === "(") {
        const end = processSubstitutionEnd(command, i + 2);
        if (end >= 0) i = end;
      }
      continue;
    }
    if (c === "'" || c === '"') quote = c;
    else if (c === "$" && next === "(") {
      const end = processSubstitutionEnd(command, i + 2);
      if (end >= 0) i = end;
    } else if (c === "&" && next === "&") {
      flush(i, "&");
      i++;
      segStart = i + 1;
    } else if (c === "|" && next === "|") {
      flush(i, "|");
      i++;
      segStart = i + 1;
    } else if (c === "|") {
      flush(i, "p");
      segStart = i + 1;
    } else if (c === ";" || c === "\n") {
      flush(i, ";");
      segStart = i + 1;
    } else if (c === "&" && (i === 0 || command[i - 1] !== ">") && next !== ">") {
      flush(i, "b");
      segStart = i + 1;
    }
  }
  flush(command.length, ";");
  return segs;
}

function assignmentValueHasBareSpace(s) {
  let quote = "";
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (quote === "'") {
      if (c === "'") quote = "";
      continue;
    }
    if (c === "\\" && i + 1 < s.length) {
      i++;
      continue;
    }
    if (quote === '"') {
      if (c === '"') quote = "";
      continue;
    }
    if (c === "'" || c === '"') {
      quote = c;
      continue;
    }
    if (c === "$" && s[i + 1] === "(") {
      const end = processSubstitutionEnd(s, i + 2);
      if (end < 0) return true;
      i = end;
      continue;
    }
    if (c === " " || c === "\t") return true;
  }
  return quote !== "";
}

function splitOneAssignment(s) {
  const eq = s.indexOf("=");
  if (eq <= 0) return null;
  const name = s.slice(0, eq);
  if (!SHELL_VAR_NAME_RE.test(name) || assignmentValueHasBareSpace(s.slice(eq + 1))) return null;
  return { name, raw: s.slice(eq + 1) };
}

function pureAssignment(seg) {
  seg = seg.trim();
  if (seg.startsWith("export ") || seg.startsWith("export\t")) return splitOneAssignment(seg.slice("export".length).trim());
  return splitOneAssignment(seg);
}

function unquoteConst(raw) {
  if (raw.length >= 2 && raw.startsWith("'") && raw.endsWith("'") && raw.split("'").length === 3) return raw.slice(1, -1);
  if (raw.length >= 2 && raw.startsWith('"') && raw.endsWith('"')) {
    const body = raw.slice(1, -1);
    if (/["`]/.test(body) || body.includes("$(")) return null;
    return body;
  }
  if (/[ \t"'`]/.test(raw)) return null;
  return raw;
}

function constLiteralBad(v) {
  const plain = v.replaceAll("$?", "");
  if (plain.includes("\n") || plain.includes("*") || plain.includes("?") || plain.includes("[") || v.includes("`") || v.includes("$(") || v.includes("${")) {
    return true;
  }
  const names = wordExpansionNames(v);
  if (names === null) return true;
  return names.some((name) => !HARMLESS_ENV_VARS.has(name));
}

function pathSecret(p) {
  return Boolean(judge.isSecret(p));
}

function parseConstValue(raw, allowMktemp, mktempState, segStart) {
  raw = raw.trim();
  if (!raw) return null;
  let subRaw = raw;
  if (subRaw.length >= 5 && subRaw.startsWith('"') && subRaw.endsWith('"') && subRaw[1] === "$" && subRaw[2] === "(") {
    subRaw = subRaw.slice(1, -1);
  }
  if (subRaw.startsWith("$(") && subRaw.endsWith(")") && processSubstitutionEnd(subRaw, 2) === subRaw.length - 1) {
    const inner = subRaw.slice(2, -1);
    if (allowMktemp && isSafeMktempSegment(inner, { stripShellKeywords, shellWords: shellWordsOf, unwrapCommandPrefixes })) {
      const idx = mktempState.idx++;
      return { valueSub: false, mktemp: true, assignedAt: segStart, inner, text: mktempPlaceholderPath(idx), secret: false };
    }
    if (!isValueClassSegment(inner) || judge.opaqueCore(inner)) return null;
    return { valueSub: true, mktemp: false, assignedAt: segStart, inner, text: "", secret: false };
  }
  const val = unquoteConst(raw);
  if (val === null || constLiteralBad(val)) return null;
  return { valueSub: false, mktemp: false, assignedAt: segStart, inner: "", text: val, secret: pathSecret(val) };
}

function shellWordsOf(s) {
  return typeof judge.shellWords === "function" ? judge.shellWords(s) : [];
}

function stripShellKeywords(words) {
  let i = 0;
  while (i < words.length && SHELL_KEYWORDS.has(words[i])) i++;
  return words.slice(i);
}

function readBinding(cmd) {
  const names = [];
  for (const a of cmd.slice(1)) {
    if (a === "-r") continue;
    if (a.startsWith("-") || !SHELL_VAR_NAME_RE.test(a)) return "";
    names.push(a);
  }
  return names.length === 1 ? names[0] : "";
}

function rebindNames(seg) {
  const words = stripShellKeywords(shellWordsOf(seg));
  if (words.length === 0) return [];
  const base = baseName(words[0]);
  const names = [];
  if (base === "read") {
    const name = readBinding(words);
    if (name) names.push(name);
  } else if (base === "printf") {
    for (let k = 1; k + 1 < words.length; k++) {
      if (words[k] === "-v" && SHELL_VAR_NAME_RE.test(words[k + 1])) names.push(words[k + 1]);
    }
  } else if (LOOP_VAR_REBINDERS.has(base)) {
    for (const a of words.slice(1)) {
      if (a.startsWith("PATH=") && wordExpansionNames(a.slice(5))?.every((n) => HARMLESS_ENV_VARS.has(n)) && !/[`;&|<>()]/.test(a.slice(5))) {
        continue;
      }
      const eq = a.indexOf("=");
      const name = eq > 0 ? a.slice(0, eq) : a;
      if (SHELL_VAR_NAME_RE.test(name)) names.push(name);
    }
  }
  return names;
}

function forLoopVar(seg) {
  const words = shellWordsOf(seg.trim());
  if (words.length < 2 || words[0] !== "for" || !SHELL_VAR_NAME_RE.test(words[1])) return "";
  return words[1];
}

function indexInside(i, ranges) {
  return ranges.some(([start, end]) => i >= start && i < end);
}

function isPathPrependExport(text) {
  const m = PATH_PREPEND_EXPORT_RE.exec(text);
  if (!m || m[1] !== m[3] || /[`;&|<>()]/.test(m[2])) return false;
  if (!m[2].includes("$PATH") && !m[2].includes("${PATH}")) return false;
  const names = wordExpansionNames(m[2]);
  return names !== null && names.every((n) => HARMLESS_ENV_VARS.has(n));
}

function constBindings(command, segs) {
  const bound = new Map();
  const poisoned = new Set();
  const invalid = new Set();
  const loops = forLoopRanges(command);
  const subshells = findSubshellSpans(command) || [];
  const allowMktemp = !commandRebindsTMPDIR(command, segs, { forLoopVar, rebindNames });
  const mktempState = { idx: 0 };
  const poison = (name) => {
    if (!name) return;
    invalid.add(name);
    poisoned.add(name);
    bound.delete(name);
  };
  const usedBefore = new Set();
  for (let segIdx = 0; segIdx < segs.length; segIdx++) {
    const seg = segs[segIdx];
    const text = command.slice(seg.start, seg.end).trim();
    if (isPathPrependExport(text)) continue; // PATH stays unbound (constBindings in opaque_constants.go)
    const insideLoop = indexInside(seg.start, loops) || indexInside(seg.start, subshells);
    const names = shellExpansionNames(text) || [];
    for (const name of names) if (!bound.has(name)) usedBefore.add(name);
    const loopName = forLoopVar(text);
    if (loopName && (bound.has(loopName) || poisoned.has(loopName))) poison(loopName);
    const assign = pureAssignment(text);
    for (const name of rebindNames(text)) if (!assign || name !== assign.name) poison(name);
    if (!assign) continue;
    if (insideLoop) {
      if (bound.has(assign.name)) poison(assign.name);
      else invalid.add(assign.name);
      continue;
    }
    const uncertain =
      seg.before === "|" || seg.before === "p" || seg.before === "b" || seg.next === "p" ||
      (seg.before === "&" && constEscapesAndChain(command, segs, segIdx, assign.name, shellExpansionNames));
    if (!assign || uncertain || usedBefore.has(assign.name) || HARMLESS_ENV_VARS.has(assign.name) || invalid.has(assign.name) || poisoned.has(assign.name) || bound.has(assign.name)) {
      poison(assign.name);
      continue;
    }
    let raw = assign.raw;
    if (raw.includes("$") && bound.size > 0) {
      const litBound = new Map();
      for (const [k, v] of bound.entries()) if (!v.valueSub && !v.mktemp && !v.secret) litBound.set(k, v);
      if (litBound.size > 0) {
        const sub = substituteVars(raw, litBound);
        if (sub !== null) raw = sub;
      }
    }
    const val = parseConstValue(raw, allowMktemp, mktempState, seg.start);
    if (!val) {
      poison(assign.name);
      continue;
    }
    bound.set(assign.name, val);
  }
  return { bound, poisoned };
}

function expansionsHit(s, names) {
  const found = shellExpansionNames(s);
  if (found === null) return false;
  return found.some((name) => names.has(name));
}

function constResultIsSecret(command, bound) {
  for (const v of bound.values()) {
    if (v.secret || (!v.valueSub && pathSecret(v.text))) return true;
  }
  return constSegmentsHaveSecret(command, splitConstSegments(command), { shellWords: shellWordsOf, pathSecret });
}

function readDollarName(s, i) {
  if (s[i] !== "$" || i + 1 >= s.length) return null;
  const n = s[i + 1];
  if (n === "{") {
    const end = s.indexOf("}", i + 2);
    const name = end < 0 ? "" : braceVarName(s.slice(i + 2, end));
    if (!name) return { fail: true };
    return { name, next: end + 1 };
  }
  if (/[A-Za-z_]/.test(n)) {
    let k = i + 1;
    while (k < s.length && /[A-Za-z0-9_]/.test(s[k])) k++;
    return { name: s.slice(i + 1, k), next: k };
  }
  if (n === "?" || n === "!") return { name: n, next: i + 2 };
  return { name: "", next: i + 1 };
}

export function substituteVars(s, vars) {
  if (!vars || vars.size === 0) return s;
  let out = "";
  let quote = "";
  let atWordStart = true;
  let commandWord = true;
  let fail = false;
  const writeRaw = (v) => {
    if (atWordStart && commandWord) fail = true;
    // Never turn expansion data into new shell syntax in judgment text.
    if ((quote === '"' && /["\\`]/.test(v)) || (!quote && /[\s'"\\`;&|()<>]/.test(v))) fail = true;
    out += v;
    atWordStart = false;
  };
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (quote === "'") {
      out += c;
      if (c === "'") quote = "";
      continue;
    }
    if (c === "\\" && i + 1 < s.length) {
      out += c + s[i + 1];
      i++;
      atWordStart = false;
      continue;
    }
    if (c === "$" && s[i + 1] === "(") {
      const end = processSubstitutionEnd(s, i + 2);
      if (end < 0) return null;
      const inner = substituteVars(s.slice(i + 2, end), vars);
      if (inner === null) return null;
      out += `$(${inner})`;
      i = end;
      atWordStart = false;
      continue;
    }
    if (quote === '"' && c === '"') {
      quote = "";
      out += c;
      continue;
    }
    if (!quote && (c === "'" || c === '"')) {
      quote = c;
      out += c;
      continue;
    }
    if (!quote && (c === ";" || c === "\n" || c === "|" || c === "(")) {
      commandWord = true;
      atWordStart = true;
      out += c;
      continue;
    }
    if (!quote && c === "&" && (i === 0 || s[i - 1] !== ">") && s[i + 1] !== ">") {
      commandWord = true;
      atWordStart = true;
      out += c;
      continue;
    }
    if (!quote && (c === " " || c === "\t" || c === "\r")) {
      if (!atWordStart) commandWord = false;
      atWordStart = true;
      out += c;
      continue;
    }
    if (c === "$" && i + 1 < s.length) {
      const got = readDollarName(s, i);
      if (!got || got.fail) return null;
      if (got.name && vars.has(got.name)) {
        const v = vars.get(got.name);
        if (v.mktemp && !mktempWordSuffixIsSafe(s, got.next, quote)) return null;
        writeRaw(v.valueSub ? `$${CMD_SUBST_VAR}` : v.text);
        i = got.next - 1;
        continue;
      }
      if (got.name) {
        out += s.slice(i, got.next);
        i = got.next - 1;
        atWordStart = false;
        continue;
      }
    }
    out += c;
    atWordStart = false;
    if (!quote && c === "=") {
      commandWord = true;
      atWordStart = true;
    }
  }
  return fail ? null : out;
}

function replaceValueSubAssignments(command, segs, bound) {
  if (bound.size === 0) return command;
  let hasMktemp = false;
  for (const v of bound.values()) {
    if (v.mktemp) {
      hasMktemp = true;
      break;
    }
  }
  let out = "";
  let prev = 0;
  for (let segIdx = 0; segIdx < segs.length; segIdx++) {
    const seg = segs[segIdx];
    const text = command.slice(seg.start, seg.end).trim();
    const assign = pureAssignment(text);
    const v = assign ? bound.get(assign.name) : null;
    let repl = "";
    if (assign && v) {
      if (v.valueSub || v.mktemp) repl = v.inner;
      else if (v.text.includes("$")) repl = ":";
      else continue;
    } else if (hasMktemp && seg.before !== "p" && seg.next !== "p") {
      const trapRepl = parseSafeMktempTrapSegment(text, seg.start, bound);
      if (!trapRepl) continue;
      repl = trapRepl;
    } else {
      continue;
    }
    out += command.slice(prev, seg.start) + repl;
    prev = seg.end;
  }
  return out + command.slice(prev);
}

export function concretizeLiterals(command) {
  command = String(command ?? "").trim();
  if (!command || containsMktempPlaceholder(command) || (!command.includes("=") && !containsFor(command))) return { text: command, status: "noop" };
  const original = command;
  command = normalizeNumericForHeaders(command);
  const segs = splitConstSegments(command);
  const { bound, poisoned } = constBindings(command, segs);
  if (poisoned.size > 0 && expansionsHit(command, poisoned)) return { text: command, status: "reject" };
  let rewritten = replaceValueSubAssignments(command, segs, bound);
  const expanded = expandLiteralForLoops(rewritten, bound, {
    substituteVars,
    forLoopVar,
    itemBlocked: (item) => pathSecret(item) || judge.isProtected(item),
    bodyWords: (body) => splitConstSegments(body).map((seg) => stripShellKeywords(shellWordsOf(body.slice(seg.start, seg.end)))),
  });
  rewritten = expanded.text;
  const substituted = substituteVars(rewritten, bound);
  if (substituted === null) return { text: command, status: "reject" };
  rewritten = substituted;
  if (rewritten === original && !expanded.changed) return { text: command, status: "noop" };
  if (constResultIsSecret(rewritten, bound)) return { text: rewritten, status: "secret" };
  return { text: rewritten, status: "applied" };
}

// Strips wrappers that only run the next command (nohup, time, exec, command,
// env NAME=value); `command -v x` is a lookup. A bare `env` prints every
// environment variable, secrets included, so it returns null (opaque).
export function unwrapCommandPrefixes(words, normalizeTool = judge.normalizeAbsoluteTool) {
  return unwrapPrefixes(words, normalizeTool || ((s) => s));
}

export function isValueClassSegment(seg) {
  seg = String(seg ?? "").trim();
  if (!seg || seg.includes("`") || /\$[A-Za-z_{!(?]/.test(seg)) return false;
  if (judge.isSafeListingPipeline?.(seg)) return true;
  let words = stripShellKeywords(shellWordsOf(seg)).filter((w) => !/^(?:\d*|&)>>?\/dev\/null$|^\d*>&[12]$/.test(w));
  if (words.length === 0) return false;
  const unwrapped = unwrapCommandPrefixes(words);
  if (!unwrapped || unwrapped.words.length === 0) return false;
  words = unwrapped.words;
  const first = judge.normalizeAbsoluteTool ? judge.normalizeAbsoluteTool(words[0]) : words[0];
  const base = baseName(first);
  const args = words.slice(1);
  if (["pwd", "date", "which", "dirname", "basename"].includes(base) || isValueClassSystem(base, args)) return true;
  if (base === "cat") {
    return args.length > 0 && args.every((a) => !a.startsWith("-") && a !== "/dev/null" && isSafeCurlOutputTarget(a, pathSecret));
  }
  if (base === "command") return args.length >= 1 && (args[0] === "-v" || args[0] === "-V");
  if (base === "go") {
    if (args[0] !== "env") return false;
    return !args.slice(1).some((a) => a === "-w" || a === "-u" || a.startsWith("-w=") || a.startsWith("-u="));
  }
  if (base === "wc") {
    return isValueClassWc(args, (p) => pathSecret(p) || judge.isProtected(p));
  }
  if (base === "curl") {
    return isValueClassCurl(args, pathSecret);
  }
  if (base === "grep" || base === "egrep" || base === "fgrep" || base === "rg") {
    let count = false;
    for (const a of args) {
      if (a === "--count" || /^-[a-zA-Z]*c[a-zA-Z]*$/.test(a)) count = true;
      else if (a === "-f" || a === "--file" || a.startsWith("-f") || a.startsWith("--file=") || a.startsWith("--pre") || a.startsWith("--hostname-bin")) {
        return false;
      }
    }
    return count;
  }
  if (base === "ps") {
    for (let i = 0; i < args.length; i++) {
      const a = args[i];
      if ((a === "-o" || a === "--format" || a === "-O") && args[i + 1]?.endsWith("=")) return true;
      if (a.startsWith("-o") && a.endsWith("=") && a.length > 2) return true;
      if (a.startsWith("--format=") && a.endsWith("=")) return true;
    }
    return false;
  }
  if (base === "git") {
    if (args.length === 0 || args[0].startsWith("-")) return false;
    if (args.length === 2 && args[0] === "branch" && args[1] === "--show-current") return true;
    return ["rev-parse", "write-tree", "merge-base", "symbolic-ref", "describe", "hash-object"].includes(args[0]);
  }
  if (base === "gofmt") return isValueClassGofmt(args);
  if (base === "realpath") return isValueClassRealpath(args);
  if (["md5", "shasum", "sha256sum", "md5sum"].includes(base)) return isValueClassChecksum(base, args);
  if (base === "xcrun") return isValueClassXcrun(args);
  return false;
}

export function commandSubsAreValueClass(s) {
  let quote = "";
  let found = s.includes("$" + CMD_SUBST_VAR);
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (quote === "'") {
      if (c === "'") quote = "";
      continue;
    }
    if (c === "\\" && i + 1 < s.length) {
      i++;
      continue;
    }
    if (!quote && c === "'") {
      quote = "'";
      continue;
    }
    if (c === '"') {
      quote = quote === '"' ? "" : '"';
      continue;
    }
    if (c === "$" && s[i + 1] === "(") {
      const end = processSubstitutionEnd(s, i + 2);
      if (end < 0) return false;
      const inner = s.slice(i + 2, end);
      if (!isValueClassSegment(inner) || judge.opaqueCore(inner)) {
        const bodyWords = (body) => splitConstSegments(body).map((seg) => stripShellKeywords(shellWordsOf(body.slice(seg.start, seg.end))));
        if (!isLoopPathTransformValueSub(s, i, inner, { harmlessEnvVars: HARMLESS_ENV_VARS, bodyWords })) return false;
      }
      found = true;
      i = end;
    }
  }
  return found;
}
