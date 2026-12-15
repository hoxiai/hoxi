// Helpers for verified venv Python paths, non-shell file heredocs, and safe
// literal assigned binary execution. Mirrors internal/runner/shellpolicy/trusted_exec_helpers.go.
import { scanShellWordSpans } from "./command-data-args.js";
import { isGlobalHoxiHomePath, isProtectedPath, isSecretPath, isSensitiveExternalPath } from "./external-path-risk.js";
import { isCredentialEnvNameLexical } from "./hoxi-path-risk.js";
import { cleanPolicyPath, isWindowsTempPath } from "./policy-paths.js";
import { inlineScriptTool } from "./script-interpreter.js";
import { splitTrustedCommandSegments } from "./trusted-case-split.js";

const MACOS_TEMP_RE = /^\/(?:private\/)?var\/folders\/[^/]+\/[^/]+\/t\//i;
const PYTHON_BINARY_NAME_RE = /^python\d*(?:\.\d+)*$/;
const REDIRECT_WORD_RE = /^(?:\d*|&)>>?$/;
const DEV_NULL_WORD_RE = /^(?:\d*|&)>>?\/dev\/null$/;
const DUP_STREAM_WORD_RE = /^\d*>&[12]$/;
const NON_SHELL_REDIR_RE = /^(?:1?>>?|>\|)$/;
const ATTACHED_OUT_REDIR_RE = /^(?:1?>>?|>\|)(.+)$/;
const ENV_ASSIGN_RE = /^[A-Za-z_][A-Za-z0-9_]*=/;
const SAFE_NODE_BARE_PKG_RE = /^[A-Za-z0-9@][A-Za-z0-9@/_.-]*$/;
const SAFE_PY_FLAGS = new Set(["-u", "-B", "-E", "-s", "-S", "-O", "-OO", "-q", "-I"]);
const SAFE_NODE_FLAGS = new Set(["--no-warnings", "--input-type=module", "--input-type=commonjs", "-c", "--check"]);
const PLANTING_TOOLS = new Set(["ln", "cp", "mv", "install", "chmod"]);
const LITERAL_BIN_PLANTING_TOOLS = new Set(["ln", "cp", "mv", "install", "chmod", "tar", "gtar", "bsdtar", "unzip", "base64", "xxd", "uudecode"]);
const LITERAL_BIN_BLOCKED_EXTS = new Set([".sh", ".bash", ".zsh", ".ksh", ".csh", ".fish", ".command", ".ps1"]);
const LITERAL_BIN_DECL_KEYWORDS = new Set(["export", "local", "readonly", "declare", "typeset"]);
const NON_SHELL_KEYWORDS = new Set(["while", "until", "do", "done", "if", "then", "else", "elif", "fi", "!"]);
const SAFE_WHOLE_VAR_WORD_RE = /^\$(?:([A-Za-z_][A-Za-z0-9_]*)|\{([A-Za-z_][A-Za-z0-9_]*)\})$/;
const SAFE_VAR_DIR_PREFIX_RE = /^\$(?:([A-Za-z_][A-Za-z0-9_]*)|\{([A-Za-z_][A-Za-z0-9_]*)\})\/(.+)$/;
const SAFE_VAR_DIR_SEG_RE = /^[A-Za-z0-9][A-Za-z0-9._+-]*$/;
const DOWNLOADER_RE = /(?:^|[\s;&|(])(?:\S*\/)?(?:curl|wget)\b/i;
const LITERAL_BIN_BLOCKED_NAMES = new Set([
  "sh", "bash", "zsh", "dash", "ksh", "mksh", "yash", "fish", "csh", "tcsh", "pwsh", "powershell", "cmd",
  "sudo", "su", "doas", "pkexec", "busybox", "chroot", "nsenter", "unshare", "rm", "rmdir", "unlink", "shred", "truncate", "srm", "chmod", "chown", "chflags", "xattr",
  "dd", "diskutil", "hdiutil", "mount", "umount", "kill", "killall", "pkill", "reboot", "shutdown",
  "eval", "exec", "env", "command", "nohup", "timeout", "gtimeout", "time", "nice", "setsid", "stdbuf", "caffeinate", "arch", "xcrun", "flock",
  "xargs", "find", "parallel", "watch", "script", "make", "gmake", "crontab", "at", "batch", "screen", "tmux", "gdb", "lldb", "vim", "vi", "nvim", "emacs",
  "python", "node", "nodejs", "perl", "ruby", "php", "lua", "deno", "rscript", "irb", "tclsh", "wish", "expect", "go", "npx", "pnpx", "bunx", "tsx", "wrangler",
  "cp", "mv", "ln", "install", "tee", "sed", "awk", "gawk", "mawk", "nawk", "tar", "unzip", "patch",
  "curl", "wget", "http", "https", "xh", "httpie", "ssh", "scp", "sftp", "rsync", "nc", "ncat", "netcat", "socat",
  "telnet", "ftp", "tftp", "openssl", "dig", "nslookup", "host", "ping", "mail", "sendmail",
  "git", "gh", "npm", "pnpm", "yarn", "bun", "cargo", "docker", "podman", "kubectl", "terraform", "helm", "twine", "gem",
  "aws", "gcloud", "az", "security", "osascript", "sandbox-exec", "printenv", "open", "launchctl", "systemctl",
  "dscl", "dseditgroup", "tccutil", "sqlite3", "defaults", "plutil", "scutil", "networksetup", "pmset",
]);
const SKIP_PREFIXES = new Set(["env", "command", "nohup", "time", "nice", "timeout", "gtimeout", "stdbuf", "caffeinate", "arch", "flock", "setsid"]);
const SHELL_KEYWORDS = new Set(["if", "then", "else", "elif", "fi", "do", "done", "while", "until", "for", "in", "case", "esac", "!", "{", "}"]);

const SAFE_NON_SHELL_FILE_EXTS = new Set([
  ".js", ".mjs", ".cjs", ".jsx", ".ts", ".mts", ".cts", ".tsx", ".py",
  ".json", ".jsonc", ".jsonl", ".html", ".htm", ".css", ".scss", ".svg",
  ".xml", ".yaml", ".yml", ".toml", ".md", ".txt", ".csv", ".sql",
  ".graphql", ".gql", ".prisma", ".vue", ".svelte", ".astro",
]);
const SAFE_NODE_SCRIPT_EXTS = new Set([".js", ".mjs", ".cjs", ".ts", ".mts", ".cts"]);
const SAFE_PY_SCRIPT_EXTS = new Set([".py"]);

const baseName = (w) => (w.includes("/") ? w.slice(w.lastIndexOf("/") + 1) : w);

function extName(p) {
  const b = baseName(p.replaceAll("\\", "/"));
  const dot = b.lastIndexOf(".");
  return dot > 0 ? b.slice(dot).toLowerCase() : "";
}

function isTempPathLexical(p) {
  const cleaned = cleanPolicyPath(p);
  return cleaned.startsWith("/tmp/") || cleaned.startsWith("/private/tmp/") || MACOS_TEMP_RE.test(cleaned) || isWindowsTempPath(cleaned);
}

function tokenizeSimpleWords(seg) {
  const tokens = [];
  let w = "", q = "";
  for (let i = 0; i < seg.length; i++) {
    const c = seg[i];
    if (q === "'") { if (c === "'") q = ""; else w += c; continue; }
    if (c === "\\" && i + 1 < seg.length) { w += seg[++i]; continue; }
    if (q === '"') { if (c === '"') q = ""; else w += c; continue; }
    if (c === "'" || c === '"') { q = c; continue; }
    if (" \t\r\n".includes(c)) { if (w) { tokens.push(w); w = ""; } continue; }
    w += c;
  }
  if (w) tokens.push(w);
  return tokens;
}

function hasPythonBinaryPlanting(fullSrc, targetSlash) {
  const targetLower = targetSlash.replace(/\/+$/, "").toLowerCase();
  const slashIdx = targetLower.lastIndexOf("/");
  const parentLower = slashIdx > 0 ? targetLower.slice(0, slashIdx) : "";
  const touchesPython = (tok) => {
    const t = String(tok || "").trim().replaceAll("\\", "/").toLowerCase();
    if (!t) return false;
    if (t === targetLower || (parentLower && (t === parentLower || t.startsWith(parentLower + "/")))) return true;
    const base = baseName(t).replace(/\.exe$/, "");
    return PYTHON_BINARY_NAME_RE.test(base);
  };
  for (const seg of splitTrustedCommandSegments(String(fullSrc || "").replace(/\\\r?\n/g, ""))) {
    const tokens = tokenizeSimpleWords(seg);
    for (let i = 0; i < tokens.length; i++) {
      const w = tokens[i];
      if (REDIRECT_WORD_RE.test(w) && i + 1 < tokens.length) {
        if (touchesPython(tokens[i + 1])) return true;
        i++;
        continue;
      }
      const m = ATTACHED_OUT_REDIR_RE.exec(w);
      if (m && !m[1].startsWith("&") && touchesPython(m[1])) return true;
    }
    let idx = 0;
    while (idx < tokens.length && (SHELL_KEYWORDS.has(tokens[idx]) || ENV_ASSIGN_RE.test(tokens[idx]))) idx++;
    while (idx < tokens.length) {
      const b = baseName(tokens[idx].replaceAll("\\", "")).toLowerCase();
      if (!SKIP_PREFIXES.has(b)) break;
      idx++;
      while (idx < tokens.length && (tokens[idx].startsWith("-") || ENV_ASSIGN_RE.test(tokens[idx]))) idx++;
    }
    if (idx >= tokens.length) continue;
    const base = baseName(tokens[idx].replaceAll("\\", "")).toLowerCase();
    if (PLANTING_TOOLS.has(base) && tokens.slice(idx + 1).some(touchesPython)) return true;
  }
  return false;
}

export function isSafeLocalVenvPythonPath(word, fullSrc = "") {
  if (!word || word.startsWith("-") || word.startsWith("~") || /['"\\<>$`*?[{()|&; \t\r\n]/.test(word)) return false;
  const slash = word.replaceAll("\\", "/");
  const rawParts = slash.split("/");
  const parts = [];
  for (const p of rawParts) {
    if (p === "..") return false;
    if (!p || p === ".") continue;
    parts.push(p);
  }
  if (parts.length < 3) return false;
  const parent = parts[parts.length - 2].toLowerCase();
  if (parent !== "bin" && parent !== "scripts") return false;
  const baseNoExt = parts[parts.length - 1].toLowerCase().replace(/\.exe$/, "");
  if (!PYTHON_BINARY_NAME_RE.test(baseNoExt)) return false;
  const lowerSlash = "/" + slash.replace(/^\/+/, "").toLowerCase() + "/";
  if (lowerSlash.includes("/.hoxi/") || lowerSlash.includes("/downloads/")) return false;
  if (isTempPathLexical(word) || isGlobalHoxiHomePath(word) || isProtectedPath(word) || isSecretPath(word) || isSensitiveExternalPath(word)) {
    return false;
  }
  if (fullSrc && hasPythonBinaryPlanting(fullSrc, slash)) return false;
  return true;
}

export function isSafeNonShellFilePath(raw) {
  const p = String(raw || "").trim();
  if (!p || p.startsWith("-") || p.startsWith("~") || /['"\\<>$`*?[\]{()|&; \t\r\n]/.test(p)) return false;
  const slash = p.replaceAll("\\", "/");
  if (slash.split("/").includes("..")) return false;
  const base = baseName(slash).toLowerCase();
  if (!base || base.startsWith(".")) return false;
  if (!SAFE_NON_SHELL_FILE_EXTS.has(extName(base))) return false;
  return !isProtectedPath(p) && !isSecretPath(p) && !isSensitiveExternalPath(p);
}

export function isSafeNonShellFileHeredocSegment(base, words) {
  if ((base !== "cat" && base !== "tee") || !words || words.length < 2) return false;
  let targets = 0;
  for (let i = 1; i < words.length; i++) {
    const a = words[i];
    if (DEV_NULL_WORD_RE.test(a) || DUP_STREAM_WORD_RE.test(a)) continue;
    if (NON_SHELL_REDIR_RE.test(a)) {
      if (i + 1 >= words.length) return false;
      const t = words[++i];
      if (t === "/dev/null") continue;
      if (!isSafeNonShellFilePath(t)) return false;
      targets++;
      continue;
    }
    const m = ATTACHED_OUT_REDIR_RE.exec(a);
    if (m && !m[1].startsWith("&")) {
      if (m[1] === "/dev/null") continue;
      if (!isSafeNonShellFilePath(m[1])) return false;
      targets++;
      continue;
    }
    if (base === "cat") {
      if (a === "-") continue;
      return false;
    }
    if (a === "-a" || a === "--append" || a === "--") continue;
    if (a.startsWith("-") || !isSafeNonShellFilePath(a)) return false;
    targets++;
  }
  return targets > 0;
}

export function isSafeFileHeredocScriptExec(base, args) {
  const family = inlineScriptTool(base);
  if (family !== "node" && family !== "python" && family !== "python3") return false;
  let scriptFound = false;
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (DEV_NULL_WORD_RE.test(a) || DUP_STREAM_WORD_RE.test(a)) continue;
    if (REDIRECT_WORD_RE.test(a)) {
      if (i + 1 >= args.length) return false;
      const t = args[++i];
      if (t !== "/dev/null" && !isSafeNonShellFilePath(t)) return false;
      continue;
    }
    const m = ATTACHED_OUT_REDIR_RE.exec(a);
    if (m && !m[1].startsWith("&")) {
      if (m[1] !== "/dev/null" && !isSafeNonShellFilePath(m[1])) return false;
      continue;
    }
    if (scriptFound) {
      if (a.includes("$(") || a.includes("`") || a.includes("<(")) return false;
      continue;
    }
    if (family === "node") {
      if (
        SAFE_NODE_FLAGS.has(a) || a === "--preserve-symlinks" || a === "--experimental-strip-types" ||
        a === "--enable-source-maps" || a === "--experimental-vm-modules" || a === "--no-deprecation" ||
        a.startsWith("--disable-warning=") || a.startsWith("--max-old-space-size=") || a.startsWith("--conditions=")
      ) {
        continue;
      }
      if (a === "--import" && i + 1 < args.length) {
        const mod = args[i + 1];
        if (!mod.startsWith(".") && !mod.startsWith("/") && !mod.includes("..") && SAFE_NODE_BARE_PKG_RE.test(mod)) {
          i++;
          continue;
        }
        return false;
      }
    } else if (SAFE_PY_FLAGS.has(a)) {
      continue;
    }
    if (a.startsWith("-") || !isSafeNonShellFilePath(a)) return false;
    const ext = extName(a);
    if (family === "node" ? !SAFE_NODE_SCRIPT_EXTS.has(ext) : !SAFE_PY_SCRIPT_EXTS.has(ext)) return false;
    scriptFound = true;
  }
  return scriptFound;
}

function countVarAssignmentsInSource(src, name) {
  if (!name) return 0;
  if (src.includes(`read ${name}`) || src.includes(`for ${name} `)) return 2;
  const escaped = name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const matches = src.match(new RegExp(`(?:^|[\\s;&|(])${escaped}\\+?=`, "g"));
  return matches ? matches.length : 0;
}

function parsePureLiteralAssignValue(rawVal) {
  if (!rawVal || /[\x00\r\n\t]/.test(rawVal)) return null;
  if (rawVal.length >= 2 && rawVal.startsWith("'") && rawVal.endsWith("'")) {
    const inner = rawVal.slice(1, -1);
    return inner && !inner.includes("'") ? inner : null;
  }
  if (rawVal.length >= 2 && rawVal.startsWith('"') && rawVal.endsWith('"')) {
    const inner = rawVal.slice(1, -1);
    return inner && !/["\\$`*?[\]{}<>;|&()]/.test(inner) ? inner : null;
  }
  if (/['"\\$`*?[\]{}<>;|&() \t]/.test(rawVal)) return null;
  return rawVal;
}

function extractSingleLiteralVarValue(fullSrc, varName) {
  if (countVarAssignmentsInSource(fullSrc, varName) !== 1) return null;
  const joined = String(fullSrc || "").replace(/\\\r?\n/g, "");
  const prefix = `${varName}=`;
  let found = "";
  let count = 0;
  for (const seg of splitTrustedCommandSegments(joined)) {
    const spans = scanShellWordSpans(seg);
    if (!spans || spans.length === 0) continue;
    let idx = 0;
    while (idx < spans.length && NON_SHELL_KEYWORDS.has(spans[idx].word)) idx++;
    if (idx < spans.length && LITERAL_BIN_DECL_KEYWORDS.has(spans[idx].word)) {
      idx++;
      if (idx < spans.length && spans[idx].word.startsWith("-")) return null;
    }
    while (idx < spans.length) {
      const rawTok = seg.slice(spans[idx].start, spans[idx].end);
      if (!ENV_ASSIGN_RE.test(rawTok)) break;
      if (rawTok.startsWith(prefix)) {
        const val = parsePureLiteralAssignValue(rawTok.slice(prefix.length));
        if (val === null) return null;
        found = val;
        count++;
      }
      idx++;
    }
  }
  return count === 1 && found ? found : null;
}

function hasLiteralBinaryPlantingOrOverwrite(fullSrc, resolvedSlash, resolvedBase) {
  const resolvedLower = resolvedSlash.replace(/\/+$/, "").toLowerCase();
  const baseLower = resolvedBase.toLowerCase();
  const touchesTarget = (tok) => {
    const t = String(tok || "").trim().replaceAll("\\", "/").toLowerCase();
    return Boolean(t) && (t === resolvedLower || t.endsWith(`/${baseLower}`) || t === baseLower);
  };
  for (const seg of splitTrustedCommandSegments(String(fullSrc || "").replace(/\\\r?\n/g, ""))) {
    const tokens = tokenizeSimpleWords(seg);
    for (let i = 0; i < tokens.length; i++) {
      const w = tokens[i];
      if (REDIRECT_WORD_RE.test(w) && i + 1 < tokens.length) {
        if (touchesTarget(tokens[i + 1])) return true;
        i++;
        continue;
      }
      const m = ATTACHED_OUT_REDIR_RE.exec(w);
      if (m && !m[1].startsWith("&") && touchesTarget(m[1])) return true;
    }
    let idx = 0;
    while (idx < tokens.length && (SHELL_KEYWORDS.has(tokens[idx]) || ENV_ASSIGN_RE.test(tokens[idx]))) idx++;
    while (idx < tokens.length) {
      const b = baseName(tokens[idx].replaceAll("\\", "")).toLowerCase();
      if (!SKIP_PREFIXES.has(b)) break;
      idx++;
      while (idx < tokens.length && (tokens[idx].startsWith("-") || ENV_ASSIGN_RE.test(tokens[idx]))) idx++;
    }
    if (idx >= tokens.length) continue;
    const base = baseName(tokens[idx].replaceAll("\\", "")).toLowerCase();
    if (LITERAL_BIN_PLANTING_TOOLS.has(base)) return true;
  }
  return false;
}

export function isSafeLiteralAssignedBinaryWord(raw, fullSrc) {
  if (!fullSrc || DOWNLOADER_RE.test(fullSrc)) return false;
  let s = String(raw || "").trim();
  if (s.length >= 2 && s.startsWith('"') && s.endsWith('"')) s = s.slice(1, -1);
  if (!s || /['"\\`*?[\] \t\r\n]/.test(s)) return false;
  let varName = "";
  let tail = "";
  const whole = SAFE_WHOLE_VAR_WORD_RE.exec(s);
  if (whole) {
    varName = whole[1] || whole[2] || "";
  } else {
    const pref = SAFE_VAR_DIR_PREFIX_RE.exec(s);
    if (!pref) return false;
    varName = pref[1] || pref[2] || "";
    tail = pref[3];
    if (/[${}]/.test(tail) || tail.includes("..")) return false;
    if (tail.split("/").some((seg) => !SAFE_VAR_DIR_SEG_RE.test(seg))) return false;
  }
  if (!varName || isCredentialEnvNameLexical(varName)) return false;
  const val = extractSingleLiteralVarValue(fullSrc, varName);
  if (!val) return false;
  const resolved = tail ? `${val.replaceAll("\\", "/").replace(/\/+$/, "")}/${tail}` : val;
  const slash = resolved.replaceAll("\\", "/");
  if (!slash.startsWith("/") && !/^[A-Za-z]:\//.test(slash)) return false;
  if (slash.split("/").includes("..")) return false;
  const lowerSlash = "/" + slash.replace(/^\/+/, "").toLowerCase() + "/";
  if (
    lowerSlash.includes("/.hoxi/") ||
    isGlobalHoxiHomePath(resolved) ||
    isProtectedPath(resolved) ||
    isSecretPath(resolved) ||
    isSensitiveExternalPath(resolved)
  ) {
    return false;
  }
  const rawBase = baseName(slash);
  if (!rawBase || rawBase.startsWith(".") || rawBase.startsWith("-")) return false;
  if (rawBase.includes(" ") && !lowerSlash.includes(".app/contents/macos/")) return false;
  const lowerBase = rawBase.toLowerCase();
  if (LITERAL_BIN_BLOCKED_EXTS.has(extName(lowerBase))) return false;
  const base = lowerBase.replace(/\.(?:exe|cmd|bat)$/, "");
  if (!base || base.startsWith("mkfs") || PYTHON_BINARY_NAME_RE.test(base) || LITERAL_BIN_BLOCKED_NAMES.has(base)) return false;
  for (const part of base.split(/\s+/).filter(Boolean)) {
    if (LITERAL_BIN_BLOCKED_NAMES.has(part) || part.startsWith("mkfs") || PYTHON_BINARY_NAME_RE.test(part)) return false;
  }
  return !hasLiteralBinaryPlantingOrOverwrite(fullSrc, slash, rawBase);
}
