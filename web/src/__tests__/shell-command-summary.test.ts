// web/src/__tests__/shell-command-summary.test.ts
import {
  analyzeShellCommand,
  stripShellBoilerplate,
  summarizeCommandStem,
} from "../components/timeline/shell-command-summary";
import { firstShellDiagnostic, resolveCollapsedToolErrorBadge } from "../components/timeline/ToolOutputView";
import { formatToolDisplayName, isReadTool, kiloToolIconName } from "../components/timeline/tool-taxonomy";
import { formatShellStep, resolveShellStep } from "../components/timeline/shell-step-display";
import { computeActivityStepSummary, createPrefixCache, resolveActiveStepDisplay } from "../components/timeline/context-activity-summary";
import { dictionaries, locale, setLocaleState, t } from "../i18n";
import type { ToolPart, ToolState } from "../services/sse-types";
import { setWorkspace, workspace } from "../store/workspace-state";
import { assertEqual, describe, it } from "./test-harness";

function makeToolPart(tool: string, state: ToolState): ToolPart {
  return {
    id: "prt_shell_sum",
    sessionID: "ses_shell_sum",
    messageID: "msg_shell_sum",
    callID: "call_shell_sum",
    type: "tool",
    tool,
    state,
  };
}

describe("shell command summary — boilerplate skipping and multi-line scripts", () => {
  it("skips set/shopt/comments/assignments/trap in multi-line scripts instead of showing bare 'set'", () => {
    const pgBuild = [
      "set -euo pipefail",
      "# Prepare PostgreSQL and build binary",
      'ROOT=$(git rev-parse --show-toplevel)',
      'export PGDATA="$ROOT/.tmp/pg"',
      'trap \'rm -rf "$PGDATA"\' EXIT',
      'mkdir -p "$PGDATA"',
      'initdb -D "$PGDATA"',
      'pg_ctl -D "$PGDATA" start',
      "go build ./cmd/hoxi",
    ].join("\n");
    const intent = analyzeShellCommand(pgBuild);
    assertEqual(intent.kind, "command");
    assertEqual(intent.summary, "initdb · pg_ctl start · go build");
    assertEqual(intent.isReadOnlyExploration, false);

    const scriptRun = "set -euo pipefail\nbash ops/test-activate-release.sh";
    assertEqual(analyzeShellCommand(scriptRun).summary, "bash test-activate-release.sh");

    const singleLineSet = "set -e; . ../.hq/topology.env; ./scripts/smoke.sh";
    assertEqual(stripShellBoilerplate("set -euo pipefail; go test ./..."), "go test ./...");
    assertEqual(analyzeShellCommand(singleLineSet).summary, "smoke.sh");
  });

  it("recognizes single-action read and search intents preceded by set/cd setup lines", () => {
    const prevRoot = workspace.rootDir;
    setWorkspace("rootDir", "/Users/dev/code/demo-app");
    try {
      const nlSed = analyzeShellCommand(
        "set -euo pipefail\ncd /Users/dev/code/demo-app\nnl -ba ops/activate-release.sh | sed -n '1,195p'"
      );
      assertEqual(nlSed.kind, "read");
      assertEqual(nlSed.targetFile, "ops/activate-release.sh");
      assertEqual(nlSed.lineRange, "1-195");
      assertEqual(nlSed.summary, "activate-release.sh:1-195");
      assertEqual(nlSed.isReadOnlyExploration, true);

      const quotedNlSed = analyzeShellCommand(
        "nl -ba -w 4 'ops/activate-release.sh' | sed -n -e '10,40p;41q'"
      );
      assertEqual(quotedNlSed.kind, "read");
      assertEqual(quotedNlSed.targetFile, "ops/activate-release.sh");
      assertEqual(quotedNlSed.lineRange, "10-40");

      const catSed = analyzeShellCommand(
        "cat -n ops/activate-release.sh | sed -n '5,25p'"
      );
      assertEqual(catSed.kind, "read");
      assertEqual(catSed.targetFile, "ops/activate-release.sh");
      assertEqual(catSed.lineRange, "5-25");

      const rgAfterSet = analyzeShellCommand(
        'set -euo pipefail\nrg -n "gate_predecessor" ops/'
      );
      assertEqual(rgAfterSet.kind, "search");
      assertEqual(rgAfterSet.searchPattern, "gate_predecessor");
      assertEqual(rgAfterSet.searchPath, "ops/");
      assertEqual(rgAfterSet.isReadOnlyExploration, true);
    } finally {
      setWorkspace("rootDir", prevRoot);
    }
  });

  it("summarizes compound exploration pipelines and drops control-flow noise like exit/if/then/fi", () => {
    const readAndSearch = [
      "nl -ba ops/activate-release.sh | sed -n '1,80p'",
      'rg -n "gate_predecessor" ops/',
    ].join("\n");
    assertEqual(
      analyzeShellCommand(readAndSearch).summary,
      'activate-release.sh:1-80 · rg "gate_predecessor"'
    );

    const searchPipeAndLs = 'rg -n "release_gate" ops/ | sed \'s/^/  /\' && ls ops/';
    assertEqual(
      analyzeShellCommand(searchPipeAndLs).summary,
      'rg "release_gate" · ls ops'
    );

    const mergeOrExit = "git merge --no-edit main || { git status --short; exit 1; }";
    assertEqual(analyzeShellCommand(mergeOrExit).summary, "git merge · git status");

    const ifBlock = [
      "set -euo pipefail",
      "if ! git merge --no-edit origin/main; then",
      "  git status --short",
      "  exit 1",
      "fi",
    ].join("\n");
    assertEqual(analyzeShellCommand(ifBlock).summary, "git merge · git status");
  });

  it("ignores heredoc bodies and multiline quoted script bodies while unwrapping bash -c", () => {
    const heredocSql = [
      "set -euo pipefail",
      "cat <<'EOF' > /tmp/init.sql",
      "SELECT 1;",
      "CREATE DATABASE hoxi_test;",
      "EOF",
      "psql -f /tmp/init.sql",
    ].join("\n");
    assertEqual(analyzeShellCommand(heredocSql).summary, "psql init.sql");

    const inlinePy = [
      "set -euo pipefail",
      "python3 -c '",
      "import sys",
      'print("ok")',
      "'",
    ].join("\n");
    assertEqual(analyzeShellCommand(inlinePy).summary, "python3");

    assertEqual(
      summarizeCommandStem("bash -lc 'set -euo pipefail\ngo test ./internal/runner/...'"),
      "go test"
    );
    assertEqual(
      summarizeCommandStem("bash -euo pipefail ops/activate-release.sh"),
      "bash activate-release.sh"
    );
    assertEqual(
      summarizeCommandStem("docker compose up -d postgres && pg_isready -h 127.0.0.1"),
      "docker compose up · pg_isready"
    );
    assertEqual(
      summarizeCommandStem("docker compose -p demo up -d"),
      "docker compose up"
    );
    assertEqual(
      summarizeCommandStem("git -p status"),
      "git status"
    );
    assertEqual(
      analyzeShellCommand(
        "set -euo pipefail\nROOT=$(git rev-parse --show-toplevel 2>/dev/null || pwd)\nPORT=$(lsof -i :5432 | awk 'NR==2 {print $2}')\ngo test ./internal/runner/..."
      ).summary,
      "go test"
    );
    assertEqual(
      summarizeCommandStem("curl -sf http://127.0.0.1:5400/health | jq ."),
      "curl 127.0.0.1:5400/health"
    );
  });

  it("falls back safely when a command contains only boilerplate", () => {
    assertEqual(analyzeShellCommand("set -euo pipefail").summary, "set -euo pipefail");
  });
});

describe("shell timeline purposes", () => {
  const running = (input: Record<string, unknown>, title?: string) =>
    makeToolPart("bash", { status: "running", input, title, time: { start: 1 } });
  const label = (part: ToolPart) => formatShellStep(resolveShellStep(part));

  it("keeps the actual stem alongside a distinct purpose through pending, running, error and completion", () => {
    const input = { command: `node -e 'checkRoutes()'`, description: "Verify checkout routes" };
    const states: ToolState[] = [
      { status: "pending", input: {}, raw: JSON.stringify(input) },
      { status: "running", input, time: { start: 1 } },
      { status: "error", input, error: "failed", time: { start: 1, end: 2 } },
      { status: "completed", input, title: input.command, output: "ok", metadata: {}, time: { start: 1, end: 2 } },
    ];
    for (const state of states) {
      const part = makeToolPart("bash", state);
      const original = JSON.stringify(part);
      assertEqual(label(part), "Verify checkout routes · node");
      assertEqual(JSON.stringify(part), original);
    }
    const cli = running({ CommandLine: "npm --prefix web test", toolSummary: "Test frontend routes" });
    cli.tool = "run_command";
    assertEqual(label(cli), "Test frontend routes · npm test");
    cli.state.input.toolSummary = "Test frontend routes · npm test";
    assertEqual(label(cli), "Test frontend routes · npm test");
    cli.state.input.toolSummary = t("toolCard.actionShell");
    assertEqual(label(cli), `${t("toolCard.shellTest")} · npm test`);
    assertEqual(label(running({ command: "git push", description: "Review repository" })), "Review repository · git push");
    assertEqual(label(running({ command: "cat docs/file.md", description: "Inspect docs" })), `${t("toolCard.actionRead")} · file.md`);
  });

  it("localizes conservative fallbacks, not script contents, tool names or outcome guesses", () => {
    const before = locale();
    try {
      setLocaleState("zh-CN");
      const zh = dictionaries["zh-CN"].toolCard;
      for (const [command, action, detail] of [
        ["git status --short", zh.shellGitStatus, "git status"],
        ["git diff --stat", zh.shellGitDiff, "git diff"],
        ["go test -v ./...", zh.shellTest, "go test"],
        ["npm --prefix web run build", zh.shellBuild, "npm run build"],
        ["pnpm run lint", zh.shellLint, "pnpm run lint"],
        ["tsc", zh.shellCompile.replace("{language}", "TypeScript"), "tsc"],
        ["npx vue-tsc --noEmit --pretty false", zh.shellTypeCheck.replace("{language}", "Vue"), "npx vue-tsc"],
        ["node -e 'const chromium = 42'", zh.shellScript, "node"],
        ["node --eval 'neverShowThis()'", zh.shellScript, "node"],
        ["python3 scripts/update.py", zh.shellScript, "python3 update.py"],
        ["bash ops/site.sh", zh.shellScript, "bash site.sh"],
        ["vue-tsc --noEmit && node -e 'other()'", zh.actionShell, "vue-tsc · node"],
        ["git diff; git push", zh.actionShell, "git diff · git push"],
        ["node --version", zh.actionShell, "node"],
        ["curl https://user:test@example.com/check?key=hidden", zh.actionShell, "curl example.com/check"],
        ["ssh staging 'git status --short'", zh.shellSSH, "ssh staging · git status --short"],
      ]) assertEqual(label(running({ command }, command)), `${action} · ${detail}`, command);
      setLocaleState("en-US");
      assertEqual(label(running({ command: "tsc --noEmit" })), "Check TypeScript types · tsc");
      assertEqual(label(running({ command: "git diff --stat" }, "git diff")), "Review changes · git diff");
    } finally { setLocaleState(before); }
  });

  it("identifies native background commands without echoing their environment or confusing paged logs", () => {
    const command = `cd /tmp/example && exec env -i PATH="$PATH" HOME="$HOME" HOST=127.0.0.1 node server.mjs`;
    const part = makeToolPart("bash", { status: "completed", input: { command, run_in_background: true },
      title: `${command} [bg_2]`, metadata: { procId: "bg_2" }, output: "", time: { start: 1, end: 2 } });
    assertEqual(label(part), `${t("toolCard.shellBackground")} · bg_2 · node server.mjs`);
    part.state.input.description = "Start preview server";
    assertEqual(label(part), "Start preview server · bg_2 · node server.mjs");
    assertEqual(label(running({ action: "list" })), t("toolCard.shellBackgroundList"));
    assertEqual(label(running({ action: "stop", procId: "bg_2", description: "List files" })), `${t("toolCard.shellBackgroundStop")} · bg_2`);
    assertEqual(label(running({ action: "output", procId: "bg_2", waitForExit: true })), `${t("toolCard.shellBackgroundWait")} · bg_2`);
    assertEqual(label(running({}, "bash output bg_2")), `${t("toolCard.shellBackgroundOutput")} · bg_2`);
    assertEqual(label(running({ action: "output", procId: "log_abc" })), `${t("toolCard.shellLogOutput")} · log_abc`);
  });

  it("keeps the known purpose and command together when a parallel step is still receiving arguments", () => {
    const part = running({ command: "node -e 'check()'", description: "Verify routes" });
    const pending = makeToolPart("bash", { status: "pending", input: {}, raw: "" });
    pending.id = "prt_waiting";
    const summary = computeActivityStepSummary([part, pending], 1, { current: createPrefixCache() });
    assertEqual(resolveActiveStepDisplay(summary).action, "");
    assertEqual(resolveActiveStepDisplay(summary).detail, "Verify routes · node (+1)");
  });

  it("does not misclassify video_read as a file read tool", () => {
    assertEqual(isReadTool("video_read"), false);
    assertEqual(isReadTool("file_read"), true);
    assertEqual(kiloToolIconName("video_read"), "video");
    assertEqual(formatToolDisplayName("video_read"), t("toolCard.actionVideoRead"));
  });
});

describe("collapsed ToolCard error badge resolution", () => {
  it("shows actual compiler locations rather than raw log text or guesses from an exit code", () => {
    const failed = (error: string) => makeToolPart("bash", {
      status: "error", input: { command: "npm test" }, error, metadata: { exitCode: 2 }, time: { start: 1, end: 2 },
    });
    assertEqual(firstShellDiagnostic(failed("banner\nsrc/cart.vue(128,6): error TS2322: details")), "cart.vue:128 · TS2322");
    assertEqual(firstShellDiagnostic(failed("src/cart.ts:3:8 - error TS2304: details")), "cart.ts:3 · TS2304");
    assertEqual(firstShellDiagnostic(failed("./main.go:5:3: undefined: fn")), "main.go:5");
    assertEqual(firstShellDiagnostic(failed("custom failure: 2\n(exit code 2)")), "");
  });
  it("surfaces explicit tool errors and non-zero completed shell exits while respecting user stop", () => {
    const errShell = makeToolPart("bash", {
      status: "error",
      input: { command: "git merge main" },
      error: "merge conflict",
      time: { start: 1, end: 2 },
    });
    assertEqual(resolveCollapsedToolErrorBadge(errShell, 1, false), "exit 1");
    assertEqual(resolveCollapsedToolErrorBadge(errShell, undefined, false), "merge conflict");
    assertEqual(resolveCollapsedToolErrorBadge(errShell, 1, true), "");

    const completedNonZeroShell = makeToolPart("bash", {
      status: "completed",
      input: { command: "git merge main" },
      output: "CONFLICT",
      title: "git merge",
      metadata: { exitCode: 1 },
      time: { start: 1, end: 2 },
    });
    assertEqual(resolveCollapsedToolErrorBadge(completedNonZeroShell, 1, false), "exit 1");
    assertEqual(resolveCollapsedToolErrorBadge(completedNonZeroShell, 0, false), "");
    assertEqual(resolveCollapsedToolErrorBadge(completedNonZeroShell, 1, true), "");

    const completedNonShell = makeToolPart("read", {
      status: "completed",
      input: { filePath: "a.go" },
      output: "ok",
      title: "a.go",
      metadata: {},
      time: { start: 1, end: 2 },
    });
    assertEqual(resolveCollapsedToolErrorBadge(completedNonShell, 1, false), "");
  });
});
