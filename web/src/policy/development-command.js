// Lexical mirror of shellpolicy.ParseDevelopmentCommand. A match is not an
// authorization: the runner must independently offer and verify the grant.
import { VAR_DIR_BLOCKED_BINARIES } from "./trusted-case-split.js";

const CALL = /^[ \t]*(?:set[ \t]+-(?:e|eu|ue)[ \t]*[;\n][ \t]*)?(sdk|SDK|flutter|FLUTTER|dart|DART|GOROOT|bin|BIN|tool|stage|script|dir)=("(?:\$PWD\/)?[A-Za-z0-9_./+-]+"|[A-Za-z0-9_./+-]+)[ \t]*[;\n][ \t]*"\$([A-Za-z]+)(\/[A-Za-z0-9_./+-]+)?"((?:[ \t]+[A-Za-z0-9_./+-]+)*)[ \t\n]*$/;
const REL = /^(?:\.\/)?[A-Za-z0-9_][A-Za-z0-9_.+-]*(?:\/[A-Za-z0-9_][A-Za-z0-9_.+-]*)*$/;
const SCRIPT = /^(?:scripts|tool)\/(?:build|check|verify|lint|test)(?:[-_][A-Za-z0-9_-]+)?\.sh$/;
const ACTIONS = new Set(["flutter:test", "flutter:analyze", "dart:analyze", "dart:test", "dart:format", "go:test", "go:vet", "go:build"]);

export function parseDevelopmentCommand(command) {
  if (typeof command !== "string" || command.length > 4096) return null;
  const m = CALL.exec(command);
  if (!m || m[0] !== command || m[1] !== m[3]) return null;
  const value = m[2].replace(/^"|"$/g, "").replace(/^\$PWD\//, "");
  const executable = value.replace(/^\.\//, "") + (m[4] || "");
  if (!REL.test(value) || !REL.test(executable) || !executable.includes("/") || executable.includes("..")) return null;
  const [action, ...args] = m[5].trim().split(/[ \t]+/);
  if (!action) return SCRIPT.test(executable) ? { kind: "project_script", executable, action: "run" } : null;
  if (args.length > 64) return null;
  const base = executable.slice(executable.lastIndexOf("/") + 1);
  if (["--version", "--help", "version"].includes(action)) {
    if (args.length) return null;
    if (!["flutter", "dart", "go"].includes(base)) {
      if (!executable.startsWith("build/") || base.includes(".") || base.toLowerCase() !== base ||
        VAR_DIR_BLOCKED_BINARIES.has(base) || /^python[0-9]*$/.test(base) || base.startsWith("mkfs")) return null;
      return { kind: "build_probe", executable, action };
    }
  } else {
    if (!ACTIONS.has(`${base}:${action}`) || (action === "format" && !args.length)) return null;
    for (const arg of args) {
      if (base === "go") {
        if (["-v", "-race", "./...", "."].includes(arg)) continue;
        if (!arg.startsWith("./")) return null;
      } else if (base === "flutter" && arg === "--no-pub") continue;
      if (!REL.test(arg) || arg.includes("..") || (base !== "go" && !arg.endsWith(".dart"))) return null;
    }
  }
  return { kind: "project_sdk", executable, action };
}
