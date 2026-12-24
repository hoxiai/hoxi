import {
  classifyInternalArtifactPath,
  extractReadExtraParams,
  formatByteCount,
  parseReadOutputStats,
  sanitizeDisplayToolInput,
} from "../components/timeline/read-tool-display";
import { summarizeStepTarget } from "../components/timeline/context-activity-summary";
import { dictionaries, setLocale, t } from "../i18n";
import type { ToolPart } from "../services/sse-types";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

describe("read tool display helpers", () => {
  it("classifies Antigravity internal brain artifacts across steps, tasks, logs, and generic cache", () => {
    setLocale("zh-CN");
    const stepArt = classifyInternalArtifactPath(
      "/Users/hugh/.gemini/antigravity-cli/brain/d65d5ddd-10ff-4e70-994e-853e49b58d9b/.system_generated/steps/41/output.txt"
    );
    assertTrue(Boolean(stepArt));
    assertEqual(stepArt!.kind, "step_output");
    assertEqual(stepArt!.action, dictionaries["zh-CN"].toolCard.actionReadStepOutput);
    assertEqual(stepArt!.label, t("toolCard.stepOutputLabel", { step: "41" }));

    const taskArt = classifyInternalArtifactPath(
      "file:///Users/hugh/.gemini/antigravity-cli/brain/conv-1/.system_generated/tasks/task-38.log"
    );
    assertEqual(taskArt?.kind, "task_log");
    assertEqual(taskArt?.label, "task-38");

    const logArt = classifyInternalArtifactPath(
      "C:\\Users\\dev\\.gemini\\antigravity\\brain\\conv-2\\.system_generated\\logs\\transcript.jsonl"
    );
    assertEqual(logArt?.kind, "session_log");
    assertEqual(logArt?.label, "transcript.jsonl");

    const cacheArt = classifyInternalArtifactPath(
      "/Users/hugh/.gemini/antigravity-cli/brain/conv-3/.system_generated/cache/blob.bin"
    );
    assertEqual(cacheArt?.kind, "runtime_cache");
    assertEqual(cacheArt?.label, "blob.bin");

    setLocale("en-US");
    const enStep = classifyInternalArtifactPath(
      "/Users/hugh/.gemini/antigravity-cli/brain/conv-1/.system_generated/steps/7/output.txt"
    );
    assertEqual(enStep?.action, dictionaries["en-US"].toolCard.actionReadStepOutput);
    assertEqual(enStep?.label, "Step #7");

    // Normal project and temp paths must not be misclassified as internal artifacts.
    assertEqual(classifyInternalArtifactPath("/Users/hugh/code/hoxi/web/src/App.tsx"), null);
    assertEqual(classifyInternalArtifactPath("/tmp/output.txt"), null);
    assertEqual(classifyInternalArtifactPath(".hoxi/worktrees/w1/output.txt"), null);
    setLocale("zh-CN");
  });

  it("parses stats-only read outputs without swallowing actual file contents", () => {
    setLocale("zh-CN");
    const stats = parseReadOutputStats("127 lines, 25721 bytes");
    assertDeepEqual(stats, {
      lines: 127,
      bytes: 25721,
      formatted: `${t("toolCard.readLinesCount", { count: 127 })} · 25.1 KB`,
    });
    assertEqual(
      parseReadOutputStats("1 line, 42 bytes")?.formatted,
      `${t("toolCard.readLineCountOne")} · 42 B`
    );
    assertEqual(
      parseReadOutputStats("0 lines, 0 bytes")?.formatted,
      `${t("toolCard.readLinesCount", { count: 0 })} · 0 B`
    );
    assertEqual(
      parseReadOutputStats("12 lines")?.formatted,
      t("toolCard.readLinesCount", { count: 12 })
    );
    assertEqual(parseReadOutputStats("2097152 bytes")?.formatted, "2 MB");

    setLocale("en-US");
    assertEqual(parseReadOutputStats("1 line, 42 bytes")?.formatted, "1 line · 42 B");
    assertEqual(parseReadOutputStats("127 lines, 25721 bytes")?.formatted, "127 lines · 25.1 KB");

    // Multi-line or real content must never be mistaken for stats-only output.
    assertEqual(parseReadOutputStats("127 lines, 25721 bytes\nconst x = 1;"), null);
    assertEqual(parseReadOutputStats("package main\nfunc main() {}"), null);
    assertEqual(parseReadOutputStats(""), null);
    assertEqual(formatByteCount(512), "512 B");
    assertEqual(formatByteCount(1536), "1.5 KB");
    assertEqual(formatByteCount(1048550), "1 MB");
    setLocale("zh-CN");
  });

  it("deduplicates identical normalized alias keys while preserving differing values", () => {
    const dup = sanitizeDisplayToolInput({
      Path: "/Users/hugh/code/hoxi/README.md",
      filePath: "/Users/hugh/code/hoxi/README.md",
      CommandLine: "git status",
      command: "git status",
      StartLine: 10,
    });
    assertDeepEqual(dup, {
      filePath: "/Users/hugh/code/hoxi/README.md",
      command: "git status",
      StartLine: 10,
    });

    // Security/fidelity: differing Path and filePath must both remain visible.
    const distinct = sanitizeDisplayToolInput({
      Path: "/repo/a.txt",
      filePath: "/repo/.env",
    });
    assertDeepEqual(distinct, {
      Path: "/repo/a.txt",
      filePath: "/repo/.env",
    });
  });

  it("extracts only non-redundant extra parameters for read tools", () => {
    const basic = extractReadExtraParams(
      {
        Path: "/repo/src/app.ts",
        filePath: "/repo/src/app.ts",
        StartLine: 1,
        EndLine: 50,
      },
      "src/app.ts",
      true
    );
    assertDeepEqual(basic, {});

    const relAndWin = extractReadExtraParams(
      {
        filePath: "C:\\Repo\\src\\app.ts",
      },
      "./c:/Repo/src/app.ts",
      false
    );
    assertDeepEqual(relAndWin, {});

    const withOptions = extractReadExtraParams(
      {
        Path: "/repo/report.pdf",
        filePath: "/repo/report.pdf",
        DocumentOptions: { StartPage: 1, EndPage: 5 },
        ByteOffset: 4096,
      },
      "report.pdf",
      false
    );
    assertDeepEqual(withOptions, {
      DocumentOptions: { StartPage: 1, EndPage: 5 },
      ByteOffset: 4096,
    });
  });

  it("summarizes internal artifact reads by human step label instead of generic output.txt", () => {
    setLocale("zh-CN");
    const part: ToolPart = {
      id: "prt_art",
      sessionID: "ses_1",
      messageID: "msg_1",
      callID: "call_1",
      type: "tool",
      tool: "read",
      state: {
        status: "completed",
        input: {
          Path: "/Users/hugh/.gemini/antigravity-cli/brain/d65d5ddd-10ff-4e70-994e-853e49b58d9b/.system_generated/steps/41/output.txt",
          filePath: "/Users/hugh/.gemini/antigravity-cli/brain/d65d5ddd-10ff-4e70-994e-853e49b58d9b/.system_generated/steps/41/output.txt",
          StartLine: 1,
          EndLine: 80,
        },
        output: "80 lines, 4096 bytes",
        title: "",
        metadata: {},
        time: { start: 1, end: 2 },
      },
    };
    assertEqual(
      summarizeStepTarget(part),
      `${t("toolCard.stepOutputLabel", { step: "41" })}:1-80`
    );
  });
});
