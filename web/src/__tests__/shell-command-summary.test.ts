// web/src/__tests__/shell-command-summary.test.ts
import {
  analyzeShellCommand,
  stripShellBoilerplate,
  summarizeCommandStem,
} from "../components/timeline/shell-command-summary";
import { resolveCollapsedToolErrorBadge } from "../components/timeline/ToolOutputView";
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

describe("collapsed ToolCard error badge resolution", () => {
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
