import { t } from "../../i18n";
import { analyzeShellCommand, type ShellCommandIntent } from "./shell-command-summary";
import {
  extractCommand, extractDescription, hasDistinctShellDescription, resolveToolInput, type ToolPart,
} from "./tool-card-helpers";

// Display only. Never use the purpose, a shortened command or these labels for
// approval, execution, stopping a process or deciding whether a step is read-only.
export interface ShellStepDisplay {
  action: string;
  detail: string;
  // Specific labels and their command must swap together in the paced status bar.
  specific?: boolean;
}

function singleLine(text: string): string {
  const line = text.replace(/[\u202a-\u202e\u2066-\u2069]/g, "").replace(/\s+/g, " ").trim();
  return line.length > 120 ? `${line.slice(0, 119)}…` : line;
}

function commandAction(intent: ShellCommandIntent): string {
  const stem = intent.summary;
  const cmd = intent.compactCommand;
  // A chain may contain writes or conditional branches not represented by the
  // first stem. Don't infer an overall goal from it or from an inline script body.
  if (intent.isCompound || stem.includes(" · ") || /(?:^|\s)(?:--help|-h|--version|--dry-run)(?:\s|$)/.test(cmd)) return "";
  if (/^(?:node|python3?|(?:npx )?(?:vue-)?tsc)\s+-[vV]$/.test(cmd)) return "";
  switch (stem) {
    case "git status": return t("toolCard.shellGitStatus");
    case "git diff": return t("toolCard.shellGitDiff");
    case "git log": return t("toolCard.shellGitLog");
    case "go vet": return t("toolCard.shellLint");
    case "go test": return t("toolCard.shellTest");
    case "go build": return t("toolCard.shellBuild");
  }
  if (/^(?:npm|pnpm|yarn|bun) (?:install|ci|add)$/.test(stem)) return t("toolCard.shellInstall");
  if (/^(?:npm run|pnpm(?: run)?|yarn(?: run)?|bun(?: run)?) build$/.test(stem)) return t("toolCard.shellBuild");
  if (/^(?:npm|pnpm|yarn|bun) (?:run )?lint$/.test(stem)) return t("toolCard.shellLint");
  if (/^(?:npm|pnpm|yarn|bun) (?:run )?test$/.test(stem)) return t("toolCard.shellTest");
  const compiler = /^(?:(?:npx|pnpm|pnpm exec|yarn|bunx) )?(vue-tsc|tsc)$/.exec(stem);
  if (compiler) {
    const language = compiler[1] === "tsc" ? "TypeScript" : "Vue";
    return /(?:^|\s)--noEmit(?=\s|$)/.test(cmd) && !/--noEmit\s+false(?:\s|$)/.test(cmd)
      ? t("toolCard.shellTypeCheck", { language })
      : t("toolCard.shellCompile", { language });
  }
  if (/^python3? -m /.test(stem)) return t("toolCard.shellModule");
  if (/^(?:node|python3?)(?: |$)|^(?:bash|sh|zsh) |^\S+\.sh$/.test(stem)) return t("toolCard.shellScript");
  return "";
}

function backgroundStep(part: ToolPart, command: string): ShellStepDisplay | undefined {
  if (part.tool.toLowerCase() !== "bash") return;
  const input = resolveToolInput(part);
  const legacy = !command && !input.action
    ? /^bash (?:background )?(output|stop|list)(?: ((?:bg|log)_[\w-]+))?$/.exec(part.state.title ?? "")
    : null;
  const action = typeof input.action === "string" ? input.action.trim().toLowerCase() : legacy?.[1];
  if (action === "list") return { action: t("toolCard.shellBackgroundList"), detail: "" };
  if (action !== "stop" && action !== "output") return;
  const id = input.procId || legacy?.[2] || part.state.metadata?.procId || part.state.metadata?.logId;
  const detail = typeof id === "string" ? singleLine(id) : "";
  if (action === "stop") return { action: t("toolCard.shellBackgroundStop"), detail };
  if (detail.startsWith("log_")) return { action: t("toolCard.shellLogOutput"), detail };
  return {
    action: input.waitForExit === true ? t("toolCard.shellBackgroundWait") : t("toolCard.shellBackgroundOutput"),
    detail,
  };
}

function shellPurpose(description: string, command: string, summary: string): string {
  if (!hasDistinctShellDescription(description, command)) return "";
  const label = singleLine(description);
  // Some clients already append the technical preview. Render it only once.
  const suffix = ` · ${summary}`;
  const desc = summary && label.endsWith(suffix) ? label.slice(0, -suffix.length).trim() : label;
  // Some adapters send a shortened first line as the title, not an intent.
  if (desc === t("toolCard.actionShell") || desc.toLowerCase() === summary.toLowerCase() ||
      command.trim().startsWith(desc.replace(/(?:…|\.\.\.)$/, ""))) return "";
  return desc;
}

export function resolveShellStep(
  part: ToolPart,
  command = extractCommand(part),
  intent = analyzeShellCommand(command),
  description = extractDescription(part),
): ShellStepDisplay & { target: string } {
  const background = backgroundStep(part, command);
  if (background) return { ...background, specific: true, target: formatShellStep(background) };
  const summary = singleLine(intent.summary);
  if (intent.kind === "read") return { action: t("toolCard.actionRead"), detail: summary, target: summary };
  if (intent.kind === "search") return { action: t("toolCard.actionSearch"), detail: summary, target: summary };

  const purpose = shellPurpose(description, command, summary);
  if (intent.kind === "ssh") {
    // Preserve the remote command, including any privilege switch. With an
    // explicit purpose, don't promote previously hidden arguments to the row.
    const detail = `ssh ${purpose ? singleLine(intent.sshHost ?? "") : summary}`;
    return { action: purpose || t("toolCard.shellSSH"), detail, specific: true, target: purpose || detail };
  }
  if (intent.kind === "list" && !purpose) return { action: t("toolCard.actionList"), detail: summary, target: summary };
  const proc = part.state.metadata?.procId;
  const backgroundID = typeof proc === "string" && /^bg_[\w-]+$/.test(proc) ? proc : "";
  const inBackground = part.state.input?.run_in_background === true || !!backgroundID;
  const action = purpose || (inBackground ? t("toolCard.shellBackground") : commandAction(intent));
  const detail = [backgroundID, summary || (!command ? singleLine(description) : "")].filter(Boolean).join(" · ");
  return { action: action || t("toolCard.actionShell"), detail, specific: !!action, target: purpose || detail };
}

export function formatShellStep(step: ShellStepDisplay): string {
  return step.detail ? `${step.action} · ${step.detail}` : step.action;
}
