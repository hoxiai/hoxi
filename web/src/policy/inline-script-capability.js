// Lexer-backed capability judge for inline Python and Node scripts in
// unattended mode and the on-demand sandbox. Mirrors
// internal/runner/shellpolicy/inline_script_capability.go.
import {
  claudeSkillPathHasAmbiguousInput,
  isProtectedPath,
  isProtectedShellReadPath,
  isSecretPath,
  isSensitiveExternalPath,
  isSensitiveExternalReadPath,
} from "./external-path-risk.js";
import {
  cleanInlinePosixPath,
  decodeInlineEscapes,
  lexInlineScript,
} from "./inline-script-literals.js";
import {
  collectInlinePathVars,
  matchingCloseParen,
  normalizeInlinePathAliases,
  rewriteRegexExecCalls,
} from "./inline-script-paths.js";
import { maskInlineDataFields } from "./inline-script-fields.js";

const STD_WRITE_RE = /\b(?:sys|process)\s*\.\s*(?:stdout|stderr)\s*\.\s*write\b/g;
const SAFE_PROCESS_RE = /\bprocess\s*\.\s*(?:argv|cwd|version|versions|platform|arch|pid|ppid|hrtime|memoryUsage|cpuUsage|uptime|stdin)\b/g;
const UNSAFE_PROCESS_RE = /\bprocess\b/;
const RE_COMPILE_RE = /\bre\s*\.\s*compile\s*\(/g;
const MAIN_GUARD_RE = /\b__(?:name|main|dirname|filename)__\b/g;
const SQL_EXEC_RE = /\.\s*execute\s*\(\s*/;
const READ_SQL_RE = /^\s*(?:select\b|pragma\s+(?:table_info|table_xinfo|index_list|index_info|index_xinfo|foreign_key_list|table_list|database_list)\b)/i;
const SQL_WRITE_RE = /\b(?:delete|drop|insert|update|alter|vacuum|attach|upsert|create|replace|reindex|pragma\s+\w+\s*=)\b/i;
const FIELD_RE = /^[A-Za-z_][A-Za-z0-9_.]*$/;
const LIT_KEY_FILE_RE = /(?:\.(?:key|pem|p12|pfx|jks|keystore|ppk|asc|gpg)|(?:^|\/)id_(?:rsa|dsa|ecdsa|ed25519)[a-z0-9_.-]*)$/i;
const CAPABILITY_BYPASS_RE = /\b(?:locals|setattr|delattr|vm|runin\w*context|constructor|createrequire|globalthis|reflect|proxy)\b|\bmodule\s*\.\s*_|\brequire\s*\([^)]*\)\s*\[|\]\s*\(/i;
const GRANTABLE_SAFE_PROCESS_RE = /\bprocess\s*\.\s*(?:exit|exitCode)\b/g;
const GRANTABLE_BLOCKED_CAP_RE = /\b(?:subprocess|system|popen\w*|spawn\w*|exec\w*|fork\w*|pty|commands|shell_exec|passthru|proc_open|open3|startfile|ctypes|cffi|dlopen|eval|compile|importlib|getattr|vars|globals|pickle|marshal|environ\w*|getenv\w*|putenv|unsetenv|ENV|smtplib|ftplib|telnetlib|paramiko|LWP|ObjC|NSTask|Function)\b|__\w+__|child_process|worker_threads|process\s*\.\s*(?:env|binding|dlopen|mainModule)|sys\s*\.\s*modules|\brequire\s*\(\s*[^'"\s)]|\bimport\s*\(|Deno\s*\.\s*(?:run|Command|env)|Bun\s*\.\s*(?:spawn|env|\$)|Net::|HTTP::|IO::Socket|%x|\bqx\b|[Dd]o\s+[Ss]hell\s+[Ss]cript/;
const GRANTABLE_DESTRUCTIVE_RE = /\b(?:unlink(?:sync)?|remove(?:dirs)?|rmdir(?:sync)?|rmtree|rm(?:sync)?|shutil|f?chmod(?:sync)?|lchmod(?:sync)?|f?chown(?:sync)?|lchown(?:sync)?|chflags|symlink(?:sync)?|hardlink|link_to|f?truncate(?:sync)?|rename(?:s|sync)?|kill\w*|signal|setuid|setgid|chroot|posix|nt|load_extension)\b|\bos\s*\.\s*replace\b/i;
const GRANTABLE_EGRESS_HEADER_RE = /\b(?:authorization|proxy-authorization|x-api-key)\b|\bbearer\s+\S/i;
const REACH_RE = /\b(?:expanduser|expandvars|homedir|userinfo|getpass|keyring|keychain|pwd|decrypt|decipher|aesgcm|fernet|private_?key)\b|\bgetpw\w*|\bhome\s*\(|\bfrom\s+(?:os|posix|nt)\s+import\b|\bimport\s+(?:os|posix|nt)\s+as\b/i;
const DYNAMIC_STRING_RE = /\b(?:chr|ord|bytes|bytearray|memoryview|fromhex|b64decode|b64encode|unhexlify|hexlify|codecs|atob|btoa|fromCharCode|fromCodePoint|getattr|setattr|delattr|globals|locals|vars|__import__|__builtins__|__dict__|__subclasses__|__class__|__bases__|__mro__|unescape|decodeURI|decodeURIComponent|TextDecoder)\b|\bBuffer\s*\.\s*(?:from|alloc\w*)\b|\bString\s*\.\s*raw\s*\(|\\(?:x[0-9a-fA-F]{2}|u[0-9a-fA-F]{4}|u\{|U[0-9a-fA-F]{8}|N\{|[0-7]{1,3})/;
const PATHLIB_RE = /\bpathlib\b|\bPath\b/;
const REPLACE_RE = /\.\s*replace\s*\(/;

const BLOCKED_NODE_MODULES = new Set([
  "child_process", "http", "https", "http2", "net", "tls", "dgram", "dns", "cluster",
  "worker_threads", "vm", "inspector", "repl", "v8", "wasi", "module", "process", "async_hooks", "trace_events", "sqlite",
]);
const GRANTABLE_BLOCKED_NODE_MODULES = new Set([
  "child_process", "cluster", "worker_threads", "vm",
  "inspector", "repl", "v8", "wasi", "module", "process", "async_hooks", "trace_events",
]);

function maskPrintIdioms(codeMask) {
  return codeMask
    .replace(STD_WRITE_RE, "print")
    .replace(SAFE_PROCESS_RE, "proc_ro")
    .replace(RE_COMPILE_RE, "re.pattern(")
    .replace(MAIN_GUARD_RE, "MAIN");
}

function leadingPyStringLiteral(s) {
  let i = 0;
  let isF = false;
  while (i < s.length && i < 2 && "rRbBuUfF".includes(s[i])) {
    if (s[i] === "f" || s[i] === "F") isF = true;
    i++;
  }
  if (i >= s.length || (s[i] !== '"' && s[i] !== "'")) return null;
  let q = s[i];
  if (s.slice(i).startsWith(q + q + q)) q = q + q + q;
  const start = i + q.length;
  for (let j = start; j < s.length; j++) {
    if (s[j] === "\\") {
      j++;
      continue;
    }
    if (s.slice(j).startsWith(q)) {
      return { body: s.slice(start, j), n: j + q.length, isF };
    }
  }
  return null;
}

function plainFStringFields(body) {
  for (let i = 0; i < body.length; i++) {
    if (body[i] === "{") {
      if (body[i + 1] === "{") {
        i++;
        continue;
      }
      const end = body.indexOf("}", i);
      if (end < 0 || !FIELD_RE.test(body.slice(i + 1, end))) return false;
      i = end;
    } else if (body[i] === "}") {
      if (body[i + 1] === "}") {
        i++;
        continue;
      }
      return false;
    }
  }
  return true;
}

function maskReadOnlySQL(code) {
  let out = "";
  let rest = code;
  while (true) {
    const m = SQL_EXEC_RE.exec(rest);
    if (!m) return out + rest;
    const afterIdx = m.index + m[0].length;
    const after = rest.slice(afterIdx);
    const lit = leadingPyStringLiteral(after);
    const sql = lit ? decodeInlineEscapes(false, lit.body, false) : null;
    if (
      lit &&
      sql !== null &&
      (!lit.isF || plainFStringFields(sql)) &&
      READ_SQL_RE.test(sql) &&
      !SQL_WRITE_RE.test(sql) &&
      !sql.trim().replace(/;$/, "").includes(";")
    ) {
      out += rest.slice(0, m.index) + '.query("sql"';
      rest = after.slice(lit.n);
      continue;
    }
    out += rest.slice(0, afterIdx);
    rest = after;
  }
}

function validateInlineRequiresWith(toks, blocked) {
  for (let i = 0; i < toks.length; i++) {
    const t = toks[i];
    if (t.kind === "tpl") {
      for (const sub of t.exprs) {
        if (!validateInlineRequiresWith(sub, blocked)) return false;
      }
      continue;
    }
    if (t.kind !== "id") continue;
    const isProp = i > 0 && toks[i - 1].kind === "op" && toks[i - 1].val === ".";
    if (t.val === "from" && !isProp && i + 1 < toks.length && toks[i + 1].kind === "str") {
      const mod = toks[i + 1].val.replace(/^node:/, "");
      if (blocked.has(mod.split("/", 1)[0])) return false;
    }
    if (t.val === "require" && !isProp) {
      if (i + 1 >= toks.length || toks[i + 1].kind !== "op" || toks[i + 1].val !== "(") return false;
      const closeIdx = matchingCloseParen(toks, i + 1);
      if (closeIdx >= toks.length || closeIdx !== i + 3 || toks[i + 2].kind !== "str") return false;
      const mod = toks[i + 2].val.replace(/^node:/, "");
      if (blocked.has(mod.split("/", 1)[0])) return false;
    }
  }
  return true;
}

function isProtectedInlineWriteLiteral(raw) {
  const p = String(raw ?? "").trim();
  if (!p) return false;
  for (const cand of [p, cleanInlinePosixPath(p)]) {
    if (!cand) continue;
    if (isProtectedPath(cand) || isSensitiveExternalPath(cand)) return true;
  }
  return false;
}

function isDisallowedInlineCapabilityLiteral(raw, secretRe) {
  if (claudeSkillPathHasAmbiguousInput(raw)) return true;
  const p = String(raw ?? "").trim();
  if (!p) return false;
  for (const cand of [p, cleanInlinePosixPath(p)]) {
    if (!cand) continue;
    if (
      isSecretPath(cand) ||
      isSensitiveExternalReadPath(cand) ||
      isProtectedShellReadPath(cand) ||
      LIT_KEY_FILE_RE.test(cand) ||
      secretRe.test(cand)
    ) {
      return true;
    }
  }
  return false;
}

export function grantableInlineCodeCategory(family, code, scanText, secretRe) {
  if (family !== "python" && family !== "python3" && family !== "node") return "dynamic";
  const isJS = family === "node";
  const rawLex = lexInlineScript(family, code);
  if (!rawLex) return "dynamic";
  if (isJS) rawLex.toks = normalizeInlinePathAliases(code, rawLex.toks);
  const capabilityCode = isJS ? maskInlineDataFields(code, rawLex.toks) : code;
  const sqlLex = lexInlineScript(family, maskReadOnlySQL(capabilityCode));
  if (!sqlLex) return "dynamic";
  const { regexVars } = collectInlinePathVars(family, code, rawLex.toks);
  let masked = maskPrintIdioms(rewriteRegexExecCalls(isJS, regexVars, sqlLex.mask));
  if (isJS) masked = masked.replace(GRANTABLE_SAFE_PROCESS_RE, "proc_ro");
  if (
    GRANTABLE_BLOCKED_CAP_RE.test(masked) ||
    (!isJS && masked.includes("`")) ||
    (isJS && UNSAFE_PROCESS_RE.test(masked)) ||
    CAPABILITY_BYPASS_RE.test(masked) ||
    DYNAMIC_STRING_RE.test(masked)
  ) {
    return "dynamic";
  }
  if (GRANTABLE_DESTRUCTIVE_RE.test(masked) || (PATHLIB_RE.test(masked) && REPLACE_RE.test(masked))) {
    return "writes";
  }
  if (REACH_RE.test(masked)) return "secret";
  if (!validateInlineRequiresWith(rawLex.toks, GRANTABLE_BLOCKED_NODE_MODULES)) return "dynamic";
  for (const lit of rawLex.lits) {
    if (isDisallowedInlineCapabilityLiteral(lit, secretRe) || isProtectedInlineWriteLiteral(lit)) {
      return "secret";
    }
    if (GRANTABLE_EGRESS_HEADER_RE.test(lit)) return "egress";
    const cat = scanText(lit);
    if (cat) return cat;
  }
  return "";
}

export function unattendedInlineCodeCategory(family, code, scriptCapabilityRe, scanText, secretRe) {
  if (family !== "python" && family !== "python3" && family !== "node") {
    return scriptCapabilityRe.test(code) ? "dynamic" : scanText(code);
  }
  const isJS = family === "node";
  const rawLex = lexInlineScript(family, code);
  if (!rawLex) return "dynamic";
  if (isJS) rawLex.toks = normalizeInlinePathAliases(code, rawLex.toks);
  const maskedLex = lexInlineScript(family, isJS ? maskInlineDataFields(code, rawLex.toks) : code);
  if (!maskedLex) return "dynamic";
  const { regexVars } = collectInlinePathVars(family, code, rawLex.toks);
  const masked = maskPrintIdioms(rewriteRegexExecCalls(isJS, regexVars, maskedLex.mask));
  if (scriptCapabilityRe.test(masked) || (isJS && UNSAFE_PROCESS_RE.test(masked)) || CAPABILITY_BYPASS_RE.test(masked)) {
    return "dynamic";
  }
  if (!validateInlineRequiresWith(rawLex.toks, BLOCKED_NODE_MODULES)) return "dynamic";
  for (const lit of rawLex.lits) {
    if (isDisallowedInlineCapabilityLiteral(lit, secretRe)) return "secret";
  }
  return "";
}
