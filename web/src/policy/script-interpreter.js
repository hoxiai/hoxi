// Interpreter recognition for the approval policy. Mirrors
// internal/runner/shellpolicy/permission_shell.go and opaque_command.go so a
// shell request that hands text to an interpreter (or an awk program) is
// treated as opaque in both ports.
import { attachedInlineCode } from "./inline-script-arguments.js";

const AWK_TOOLS = new Set(["awk", "gawk", "mawk", "nawk"]);
const INTERPRETER_VERSION_RE = /^[0-9]+(?:\.[0-9]+)*$/;
const AWK_EXEC_RE = /\bsystem\s*\(/i;
const INLINE_SCRIPT_FLAGS = new Set(["-c", "-e", "--eval", "-p", "--print", "-"]);
const INTERP_VALUE_FLAGS = new Set(["-m", "-W", "-X", "-r", "--require", "--import", "-I", "-C"]);
const INTERP_STANDALONE_REDIR_RE = /^(?:\d*|&)(?:>>?|>\||<<?|<&|>&|<>)$/;
const INTERP_ATTACHED_REDIR_RE = /^(?:\d*|&)(?:>>?|>\||<<?|<&|>&|<>).+$/;
const INTERP_INFO_FLAGS = new Set(["-V", "--version", "-h", "--help"]);
const DYNAMIC_PYTHON_MODULES = new Set(["code", "pdb", "idlelib", "runpy", "trace", "profile", "cprofile"]);
const isInterpStdinPath = (p) => p === "/dev/stdin" || p === "/dev/fd/0" || p === "/proc/self/fd/0";

// inlineScriptTool resolves an interpreter binary, including version-suffixed
// names such as python3.12, node20 or ruby3.2, to its canonical family.
export function inlineScriptTool(base) {
  for (const name of ["python", "python3", "node", "perl", "ruby", "php"]) {
    if (base === name) return name;
    if (base.startsWith(name) && INTERPRETER_VERSION_RE.test(base.slice(name.length))) return name;
  }
  if (base === "nodejs") return "node";
  return "";
}

// awkProgramExecutes reports whether an awk-family invocation carries an inline
// program whose reach cannot be verified: system() calls, command pipes, or a
// program read from a file all execute outside the shell's static view.
export function awkProgramExecutes(base, args) {
  if (!AWK_TOOLS.has(base)) return false;
  const program = [];
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a === "--") continue;
    if (a === "-f" || a === "--file" || a.startsWith("-f") || a.startsWith("--file=")) return true;
    if (a === "-F" || a === "--field-separator" || a === "-v" || a === "--assign") { i++; continue; }
    if (a.startsWith("-F") || a.startsWith("-v") || a.startsWith("--")) continue;
    if (a.startsWith("-") && a !== "-") continue;
    program.push(a);
  }
  if (program.length === 0) return true;
  const text = program.join(" ");
  return AWK_EXEC_RE.test(text) || awkTextHasPipe(text);
}

function awkTextHasPipe(text) {
  let inString = false;
  let inRegex = false;
  let canStartRegex = true;
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (inString) {
      if (c === "\\") i++;
      else if (c === '"') { inString = false; canStartRegex = false; }
      continue;
    }
    if (inRegex) {
      if (c === "\\") i++;
      else if (c === "/") { inRegex = false; canStartRegex = false; }
      continue;
    }
    if (c === '"') {
      inString = true;
    } else if (c === "/") {
      if (canStartRegex && text.indexOf("/", i + 1) >= 0) inRegex = true;
    } else if (c === "|") {
      if (i + 1 < text.length && text[i + 1] === "|") {
        i++;
        canStartRegex = true;
        continue;
      }
      return true;
    } else if (c === " " || c === "\t" || c === "\n" || c === "\r") {
      // keep canStartRegex
    } else if ("~!, (;{}:?&=".includes(c)) {
      canStartRegex = true;
    } else {
      canStartRegex = false;
    }
  }
  return false;
}

export function hasInlineScriptFlag(base, args) {
  if (args.length === 0) return true;
  let sawNonStdin = false;
  let afterDash = false;
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a.startsWith("#")) break;
    if (INTERP_STANDALONE_REDIR_RE.test(a)) {
      i++;
      continue;
    }
    if (INTERP_ATTACHED_REDIR_RE.test(a)) continue;
    if (afterDash) return a === "-" || isInterpStdinPath(a);
    if (attachedInlineCode(base, a) || (base === "node" && (a === "-pe" || a === "-ep"))) return true;
    if (a === "--") {
      afterDash = true;
      continue;
    }
    if (a === "-" || INLINE_SCRIPT_FLAGS.has(a) || a.startsWith("-c") || a.startsWith("-e") || a.startsWith("--eval=") || a.startsWith("--print=")) {
      return true;
    }
    if ((base === "perl" || base === "ruby") && a.startsWith("-") && !a.startsWith("--") && /[eEp]/.test(a.slice(1))) return true;
    if (base === "php" && a.startsWith("-r")) return true;
    if (a === "-m" && (base === "python" || base === "python3")) {
      const next = args[i + 1];
      if (
        !next ||
        next.startsWith("#") ||
        INTERP_STANDALONE_REDIR_RE.test(next) ||
        INTERP_ATTACHED_REDIR_RE.test(next) ||
        next === "-" ||
        DYNAMIC_PYTHON_MODULES.has(next.trim().toLowerCase())
      ) {
        return true;
      }
      sawNonStdin = true;
      i++;
      continue;
    }
    if (INTERP_VALUE_FLAGS.has(a)) {
      i++;
      continue;
    }
    if (INTERP_INFO_FLAGS.has(a) || (a === "-v" && base !== "python" && base !== "python3") || (a === "--test" && base === "node")) {
      sawNonStdin = true;
      continue;
    }
    if (!a.startsWith("-")) return isInterpStdinPath(a);
  }
  return !sawNonStdin;
}

export function isSafeKillProbeArgs(args) {
  let pids = null;
  if (args.length >= 2 && args[0] === "-0") pids = args.slice(1);
  else if (args.length >= 3 && (args[0] === "-s" || args[0] === "-n") && args[1] === "0") pids = args.slice(2);
  return Boolean(pids) && pids.every((a) => /^[1-9]\d*$/.test(a));
}
