import { createRoot, createSignal } from "solid-js";
import { reconcile, unwrap } from "solid-js/store";
import {
  createComposerKeyDownHandler,
  isComposerIMEEvent,
} from "../components/timeline/composer-keyboard";
import {
  applyAutocompleteToken,
  applySlashCommandToken,
  buildSlashCommandSuggestions,
  countCompletedCommandArgs,
  findAutocompleteToken,
  inspectActiveSlashCommand,
  removeLeadingSlashCommand,
  splitCommandHintSlots,
} from "../components/timeline/composer-autocomplete";
import {
  classifyAttachmentKind,
  createImageAttachments,
  createPasteCollapse,
  createPromptHistory,
  createSessionDraftSync,
  MAX_ATTACHMENT_BYTES,
  MAX_ATTACHMENTS,
} from "../components/timeline/composer-hooks";
import { guessFetchedModelDraft } from "../components/models/custom-endpoint-helpers";
import { hoxiAPI } from "../services/api";
import {
  bindComposerQueuedEditBridge,
  cancelQueuedEditInComposer,
  clearLocalPromptHistory,
  drainNextQueuedPrompt,
  editQueuedPrompt,
  enqueueSessionPrompt,
  forgetPromptQueueState,
  FRECENCY_HALF_LIFE_MS,
  FRECENCY_MAX_AGE_MS,
  getComposerSkill,
  initializeSessionAI,
  normalizeReusablePrompt,
  rankFrequentPromptCompletion,
  selectComposerSkill,
  setWorkspace,
  submitSessionPrompt,
  updateFrecencyEntries,
  workspace,
  type PromptFrecencyEntry,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, describe, it } from "./test-harness";

describe("Composer IME keyboard guard", () => {
  const enter = { key: "Enter", keyCode: 13, isComposing: false };

  it("leaves composition keys to the IME before any composer shortcuts", () => {
    for (const key of ["Enter", " ", "Tab", "ArrowUp", "ArrowDown", "Escape"]) {
      assertEqual(isComposerIMEEvent({ ...enter, key }, true), true);
      assertEqual(isComposerIMEEvent({ ...enter, key, isComposing: true }, false), true);
    }
  });

  it("recognizes WebKit's commit Enter even after compositionend", () => {
    assertEqual(isComposerIMEEvent({ ...enter, keyCode: 229 }, false), true);
    assertEqual(isComposerIMEEvent({ ...enter, key: "Process" }, false), true);
  });

  it("allows the next ordinary Enter and other keys after composition finishes", () => {
    assertEqual(isComposerIMEEvent(enter, true), true);
    assertEqual(isComposerIMEEvent(enter, false), false);
    for (const key of ["Tab", "ArrowUp", "ArrowDown", "Escape"]) {
      assertEqual(isComposerIMEEvent({ ...enter, key }, false), false);
    }
  });
});

describe("Composer cursor-aware autocomplete token", () => {
  it("detects @mention tokens at the end, in the middle of a sentence, and adjacent to CJK text", () => {
    const endToken = findAutocompleteToken("check @src/app", 14);
    assertDeepEqual(endToken, {
      mode: "file",
      query: "src/app",
      start: 6,
      end: 14,
    });

    const midSentence = "please review @comp before shipping";
    // Cursor right after "@comp" (offset 19)
    const midToken = findAutocompleteToken(midSentence, 19);
    assertDeepEqual(midToken, {
      mode: "file",
      query: "comp",
      start: 14,
      end: 19,
    });

    const applied = applyAutocompleteToken(midSentence, midToken!, "@src/components/Composer.tsx ");
    assertEqual(applied.text, "please review @src/components/Composer.tsx before shipping");
    assertEqual(applied.cursor, 43);

    // Adjacent to CJK text without spaces before or after
    const cjkMention = "\u8bf7\u68c0\u67e5@changes\u7136\u540e\u63d0\u4ea4";
    assertDeepEqual(findAutocompleteToken(cjkMention, 11), {
      mode: "file",
      query: "changes",
      start: 3,
      end: 11,
    });
  });

  it("detects /skill and /command tokens at any position while ignoring URLs and multi-segment paths", () => {
    const cmdToken = findAutocompleteToken("/rev extra args", 4);
    assertDeepEqual(cmdToken, {
      mode: "command",
      query: "rev",
      start: 0,
      end: 4,
    });

    const applied = applyAutocompleteToken("/rev extra args", cmdToken!, "/review ");
    assertEqual(applied.text, "/review extra args");
    assertEqual(applied.cursor, 8);

    // Mid-sentence slash after whitespace
    assertDeepEqual(findAutocompleteToken("please use /tools to inspect", 17), {
      mode: "command",
      query: "tools",
      start: 11,
      end: 17,
    });

    // Slash adjacent to CJK text without spaces
    assertDeepEqual(findAutocompleteToken("\u5e2e\u6211\u7528/skill-authoring\u4f18\u5316", 19), {
      mode: "command",
      query: "skill-authoring",
      start: 3,
      end: 19,
    });

    // Multi-segment file paths and URLs are not slash commands
    assertEqual(findAutocompleteToken("check path /usr/local", 15), null);
    assertEqual(findAutocompleteToken("check path /usr/local", 21), null);
    assertEqual(findAutocompleteToken("visit https://hoxi.ai", 14), null);
    assertEqual(findAutocompleteToken("run ./build.sh", 6), null);
  });
});

describe("Composer image paste & custom model vision inference", () => {
  it("defaults chat and custom models to supporting image and reasoning while excluding utility endpoints", () => {
    for (const modelID of [
      "claude-opus-4-6",
      "MiniMax-M2.7",
      "my-company-internal-agent-v1",
      "custom-gateway-model",
    ]) {
      const draft = guessFetchedModelDraft({ id: modelID, name: modelID });
      assertEqual(draft.image, true);
      assertEqual(draft.reasoning, true);
    }

    const embed = guessFetchedModelDraft({
      id: "text-embedding-3-small",
      name: "text-embedding-3-small",
    });
    assertEqual(embed.image, false);
    assertEqual(embed.reasoning, false);
  });

  it("extracts inline data:image HTML clipboard paste and passes ordinary text through", () => {
    const attach = createImageAttachments();
    let prevented = false;
    const htmlPasteEvt = {
      preventDefault: () => {
        prevented = true;
      },
      clipboardData: {
        items: [],
        files: [],
        getData: (type: string) =>
          type === "text/html"
            ? '<img src="data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==" />'
            : "",
      },
    } as unknown as ClipboardEvent;

    assertEqual(attach.handleClipboardPaste(htmlPasteEvt), true);
    assertEqual(prevented, true);
    assertEqual(attach.images().length, 1);
    assertEqual(attach.images()[0]?.mime, "image/png");

    let textPrevented = false;
    const textPasteEvt = {
      preventDefault: () => {
        textPrevented = true;
      },
      clipboardData: {
        items: [],
        files: [],
        getData: (type: string) => (type === "text/plain" ? "ordinary prompt text" : ""),
      },
    } as unknown as ClipboardEvent;

    assertEqual(attach.handleClipboardPaste(textPasteEvt), false);
    assertEqual(textPrevented, false);
  });

  it("classifies images, PDFs, spreadsheets, documents, text/code files and rejects unsupported binaries", () => {
    assertEqual(classifyAttachmentKind("shot.png", "image/png"), "image");
    assertEqual(classifyAttachmentKind("photo.heic", ""), "image");
    assertEqual(classifyAttachmentKind("spec.pdf", "application/pdf"), "pdf");
    assertEqual(classifyAttachmentKind("budget.xlsx", ""), "spreadsheet");
    assertEqual(classifyAttachmentKind("report.xls", "application/vnd.ms-excel"), "spreadsheet");
    assertEqual(classifyAttachmentKind("metrics.csv", "text/csv"), "spreadsheet");
    assertEqual(classifyAttachmentKind("data.tsv", ""), "spreadsheet");
    assertEqual(classifyAttachmentKind("sheet.ods", ""), "spreadsheet");
    assertEqual(classifyAttachmentKind("proposal.docx", ""), "document");
    assertEqual(classifyAttachmentKind("roadmap.pptx", ""), "document");
    assertEqual(classifyAttachmentKind("notes.txt", "text/plain"), "text");
    assertEqual(classifyAttachmentKind("main.go", ""), "text");
    assertEqual(classifyAttachmentKind("archive.zip", "application/octet-stream"), null);
  });

  it("surfaces clear notices for unsupported files, oversized files, and count limits", () => {
    const attach = createImageAttachments();

    // Unsupported binary file
    attach.addFile({
      name: "installer.dmg",
      type: "application/x-apple-diskimage",
      size: 1024,
    } as File);
    assertEqual(attach.images().length, 0);
    assertEqual(Boolean(attach.notice()?.includes("installer.dmg")), true);

    // Oversized file
    attach.clearNotice();
    attach.addFile({
      name: "huge.pdf",
      type: "application/pdf",
      size: MAX_ATTACHMENT_BYTES + 1024,
    } as File);
    assertEqual(attach.images().length, 0);
    assertEqual(Boolean(attach.notice()?.includes("huge.pdf")), true);

    // Count limit via HTML paste
    for (let i = 0; i < MAX_ATTACHMENTS + 2; i++) {
      attach.handleClipboardPaste({
        preventDefault: () => {},
        clipboardData: {
          items: [],
          files: [],
          getData: (type: string) =>
            type === "text/html"
              ? '<img src="data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==" />'
              : "",
        },
      } as unknown as ClipboardEvent);
    }
    assertEqual(attach.images().length, MAX_ATTACHMENTS);
    assertEqual(Boolean(attach.notice()?.includes(String(MAX_ATTACHMENTS))), true);
  });
});

describe("Queued prompt re-editing & prompt history safety", () => {
  it("does not overwrite non-empty edited text on ArrowUp or clear restored drafts on ArrowDown", () => {
    createRoot((dispose) => {
      try {
        const [sid] = createSignal<string | null>("ses_hist_guard");
        const history = createPromptHistory(sid);
        history.recordPrompt("Earlier prompt");
        history.recordPrompt("Queued prompt original");

        // While editing non-empty text (not browsing history), ArrowUp must not replace it
        assertEqual(
          history.navigateHistory("up", "Queued prompt edited", 0),
          null
        );
        assertEqual(
          history.navigateHistory("up", "Queued prompt edited", 10),
          null
        );

        // Browsing from an empty composer works, and resetHistoryCursor prevents a stale
        // ArrowDown from wiping a newly restored queued prompt back to ""
        assertEqual(history.navigateHistory("up", "", 0), "Queued prompt original");
        history.resetHistoryCursor();
        assertEqual(
          history.navigateHistory("down", "Restored queued prompt", 22),
          null
        );
      } finally {
        dispose();
      }
    });
  });

  it("preserves queued prompts across re-edits, Escape cancel, stashed drafts, drain races and session switches", async () => {
    const saved = structuredClone(unwrap(workspace));
    const savedSend = hoxiAPI.sendPromptAsync;
    const sid = "ses_queue_reedit";
    const other = "ses_queue_other";
    try {
      const modelA = { providerID: "openai", modelID: "gpt-5" };
      const modelSpecial = { providerID: "anthropic", modelID: "claude-opus-4-6" };
      setWorkspace("providers", [
        { id: "openai", name: "OpenAI", models: { "gpt-5": { id: "gpt-5" } } },
        { id: "anthropic", name: "Anthropic", models: { "claude-opus-4-6": { id: "claude-opus-4-6" } } },
      ]);
      setWorkspace("sessions", [
        { id: sid, title: "Queue Edit", directory: "/proj", time: { created: 1, updated: 1 } },
        { id: other, title: "Other", directory: "/proj", time: { created: 1, updated: 1 } },
      ]);
      setWorkspace("rootDir", "/proj");
      setWorkspace("activeSessionID", sid);
      setWorkspace("statusBySession", sid, { type: "busy" });
      initializeSessionAI(sid, { model: modelA, agent: "build", effort: "medium" });

      await createRoot(async (dispose) => {
        const [text, setText] = createSignal("");
        const [cursor, setCursor] = createSignal(0);
        const sessionID = () => workspace.activeSessionID;
        const imgAttach = createImageAttachments(sessionID, () => workspace.rootDir);
        const pasteCollapse = createPasteCollapse();
        const promptHistory = createPromptHistory(sessionID);
        const draftSync = createSessionDraftSync({
          sessionID,
          directory: () => workspace.rootDir,
          text,
          setText,
          imgAttach,
          pasteCollapse,
          onAfterRestore: () => {},
        });
        const bridge = bindComposerQueuedEditBridge({
          sessionID,
          getText: text,
          setText,
          setCursorOffset: setCursor,
          getExpandedText: () => pasteCollapse.expandIntoPrompt(text()),
          getPromptAttachments: () => imgAttach.toPromptAttachments(),
          getImages: () => imgAttach.images(),
          replaceImages: (items) => imgAttach.replaceImages(items),
          restoreFromAttachments: (atts) => imgAttach.restoreFromAttachments(atts),
          getPastes: () => pasteCollapse.pastes(),
          replacePastes: (items) => pasteCollapse.replacePastes(items),
          getSelectedSkill: () => getComposerSkill(sessionID()) ?? null,
          selectSkill: (id, sk, dir) => selectComposerSkill(id, sk, undefined, dir),
          resetHistoryCursor: () => promptHistory.resetHistoryCursor(),
          focusEnd: (len) => setCursor(len),
          onDrain: (id) => void drainNextQueuedPrompt(id),
        });
        try {
          const q1 = enqueueSessionPrompt(sid, "First queued task", {
            model: modelSpecial,
            effort: "high",
            system: "Keep strict types",
          });
          const q2 = enqueueSessionPrompt(sid, "Second queued task");

          // User has an unsent draft in the composer before clicking Edit on q1
          setText("Unsent scratch note");
          editQueuedPrompt(sid, q1.id);
          bridge.syncDraftEdit();
          assertEqual(text(), "First queued task");
          assertEqual(cursor(), "First queued task".length);
          assertEqual(workspace.queuedPromptsBySession[sid].length, 1);
          assertEqual(workspace.queuedPromptsBySession[sid][0].id, q2.id);

          // Turn finishes while user is still editing q1 (at index 0): q2 must NOT jump ahead
          const dispatched: Array<{ id: string; text: string }> = [];
          hoxiAPI.sendPromptAsync = async (id, promptText) => {
            dispatched.push({ id, text: promptText });
          };
          setWorkspace("statusBySession", sid, { type: "idle" });
          await drainNextQueuedPrompt(sid);
          assertEqual(dispatched.length, 0);
          assertEqual(workspace.queuedPromptsBySession[sid].length, 1);

          // Put session back to busy and switch directly to editing q2 after modifying q1:
          // q1 (with the user's edits) is restored to index 0 instead of being lost
          setWorkspace("statusBySession", sid, { type: "busy" });
          setText("First queued task (edited)");
          editQueuedPrompt(sid, q2.id);
          bridge.syncDraftEdit();
          assertEqual(text(), "Second queued task");
          assertEqual(workspace.queuedPromptsBySession[sid].length, 1);
          assertEqual(workspace.queuedPromptsBySession[sid][0].id, q1.id);
          assertEqual(workspace.queuedPromptsBySession[sid][0].text, "First queued task (edited)");

          // Pressing Escape cancels editing q2, restores q2 at index 1, and restores the stashed scratch note
          assertEqual(cancelQueuedEditInComposer(sid), true);
          assertEqual(text(), "Unsent scratch note");
          assertEqual(workspace.queuedPromptsBySession[sid].length, 2);
          assertEqual(workspace.queuedPromptsBySession[sid][0].id, q1.id);
          assertEqual(workspace.queuedPromptsBySession[sid][1].id, q2.id);
          assertEqual(workspace.queuedPromptsBySession[sid][1].text, "Second queued task");

          // Edit q1 again and submit while busy: q1 returns to index 0 (not appended to the end)
          // and keeps its original ID and system prompt, while the stashed scratch note returns
          editQueuedPrompt(sid, q1.id);
          bridge.syncDraftEdit();
          setText("First queued task (final)");
          const stashed = bridge.popStashedBeforeSend(sid);
          bridge.applyAfterClear(sid, "/proj", true, stashed);
          await submitSessionPrompt("First queued task (final)", sid, { directory: "/proj" });
          assertEqual(text(), "Unsent scratch note");
          assertEqual(workspace.queuedPromptsBySession[sid].length, 2);
          assertEqual(workspace.queuedPromptsBySession[sid][0].id, q1.id);
          assertEqual(workspace.queuedPromptsBySession[sid][0].text, "First queued task (final)");
          assertEqual(workspace.queuedPromptsBySession[sid][0].system, "Keep strict types");
          assertEqual(workspace.queuedPromptsBySession[sid][1].id, q2.id);

          // Switching sessions mid-edit automatically flushes the edited queued prompt back to its slot
          editQueuedPrompt(sid, q2.id);
          bridge.syncDraftEdit();
          setText("Second queued task (switched away)");
          setWorkspace("activeSessionID", other);
          draftSync.sync();
          assertEqual(workspace.queuedPromptsBySession[sid].length, 2);
          assertEqual(workspace.queuedPromptsBySession[sid][1].id, q2.id);
          assertEqual(workspace.queuedPromptsBySession[sid][1].text, "Second queued task (switched away)");
        } finally {
          bridge.dispose();
          dispose();
        }
      });
      } finally {
        forgetPromptQueueState([sid, other]);
        hoxiAPI.sendPromptAsync = savedSend;
        setWorkspace(reconcile(saved));
      }
    });
  });

describe("Slash command active chip, CJK command names, and mid-sentence hoisting", () => {
  // "\u4f30\u503c" = "估值", "\u4f30" = "估", "\u817e\u8baf\u63a7\u80a1" = "腾讯控股", "\u5206\u6790" = "分析"
  const valName = "\u4f30\u503c";
  const valPrefix = "\u4f30";
  const targetCompany = "\u817e\u8baf\u63a7\u80a1";
  const analyzeWord = "\u5206\u6790";
  const sampleCommands = [
    {
      name: valName,
      description: "DCF & comparable company valuation",
      source: "command" as const,
      agent: "plan",
      hints: ["<ticker>"],
    },
    {
      name: "fe:audit",
      description: "Audit frontend accessibility",
      source: "command" as const,
      hints: ["<component>"],
    },
    {
      name: "demo-skill",
      description: "Skill entry should not match as command chip",
      source: "skill" as const,
    },
  ];

  it("supports CJK command names and leading Chinese IME full-width slash key (U+3001)", () => {
    assertDeepEqual(findAutocompleteToken(`/${valPrefix}`, 2), {
      mode: "command",
      query: valPrefix,
      start: 0,
      end: 2,
    });
    assertDeepEqual(findAutocompleteToken(`\u3001${valPrefix}`, 2), {
      mode: "command",
      query: valPrefix,
      start: 0,
      end: 2,
    });
    // Mid-sentence Chinese enumeration comma (U+3001) must not trigger command autocomplete
    assertEqual(findAutocompleteToken("A\u3001B\u3001C", 3), null);

    const suggestions = buildSlashCommandSuggestions({
      commands: sampleCommands,
      skills: [],
      query: valPrefix,
      runtime: "native",
      isHidden: () => false,
    });
    assertEqual(suggestions.length, 1);
    assertEqual(suggestions[0]?.label, `/${valName}`);
    assertEqual(suggestions[0]?.insertText, `/${valName} `);

    const fromIme = applySlashCommandToken(
      `\u3001${valPrefix}`,
      { start: 0, end: 2 },
      `/${valName} `
    );
    assertEqual(fromIme.text, `/${valName} `);
    assertEqual(fromIme.cursor, 4);
  });

  it("hoists mid-sentence slash commands to index 0 while preserving arguments", () => {
    const midEndInput = `${targetCompany} /${valPrefix}`;
    const midEnd = findAutocompleteToken(midEndInput, 7)!;
    const hoistedEnd = applySlashCommandToken(midEndInput, midEnd, `/${valName} `);
    assertEqual(hoistedEnd.text, `/${valName} ${targetCompany}`);
    assertEqual(hoistedEnd.cursor, 8);

    const midBetweenInput = `${analyzeWord} /${valPrefix} ${targetCompany}`;
    const midBetween = findAutocompleteToken(midBetweenInput, 5)!;
    const hoistedBetween = applySlashCommandToken(midBetweenInput, midBetween, `/${valName} `);
    assertEqual(hoistedBetween.text, `/${valName} ${analyzeWord} ${targetCompany}`);
    assertEqual(hoistedBetween.cursor, 6);
  });

  it("resolves active leading slash commands, tracks positional hint slots, and removes prefix cleanly", () => {
    assertDeepEqual(splitCommandHintSlots(["<ticker> <method> [discount rate]"]), [
      "<ticker>",
      "<method>",
      "[discount rate]",
    ]);
    assertEqual(countCompletedCommandArgs(""), 0);
    assertEqual(countCompletedCommandArgs(" 00700"), 0);
    assertEqual(countCompletedCommandArgs(" 00700 "), 1);
    assertEqual(countCompletedCommandArgs(' "Berkshire Hathaway"'), 0);
    assertEqual(countCompletedCommandArgs(' "Berkshire Hathaway" '), 1);
    assertEqual(countCompletedCommandArgs(' "Berkshire Hathaway" DCF'), 1);
    assertEqual(countCompletedCommandArgs(' "Berkshire Hathaway" DCF '), 2);

    assertDeepEqual(inspectActiveSlashCommand(`/${valName} `, sampleCommands), {
      name: valName,
      rawToken: `/${valName}`,
      description: "DCF & comparable company valuation",
      hints: ["<ticker>"],
      hintSlots: ["<ticker>"],
      activeArgIndex: 0,
      agent: "plan",
      model: undefined,
      subtask: undefined,
      hasArgs: false,
    });
    assertDeepEqual(inspectActiveSlashCommand(`/${valName} ${targetCompany} 00700`, sampleCommands), {
      name: valName,
      rawToken: `/${valName}`,
      description: "DCF & comparable company valuation",
      hints: ["<ticker>"],
      hintSlots: ["<ticker>"],
      activeArgIndex: 1,
      agent: "plan",
      model: undefined,
      subtask: undefined,
      hasArgs: true,
    });
    // Nested `/fe/audit` alias matches `fe:audit`
    const nested = inspectActiveSlashCommand("/fe/audit Composer.tsx", sampleCommands);
    assertEqual(nested?.name, "fe:audit");
    assertEqual(nested?.rawToken, "/fe/audit");
    assertEqual(nested?.activeArgIndex, 0);
    assertEqual(nested?.hasArgs, true);

    // Non-leading text, unknown commands, and skills do not activate command chip
    assertEqual(inspectActiveSlashCommand(`please /${valName} ${targetCompany}`, sampleCommands), null);
    assertEqual(inspectActiveSlashCommand("/unknown-cmd arg", sampleCommands), null);
    assertEqual(inspectActiveSlashCommand("/demo-skill arg", sampleCommands), null);

    assertEqual(removeLeadingSlashCommand(`/${valName} ${targetCompany}`), targetCompany);
    assertEqual(removeLeadingSlashCommand(`  /${valName}   `), "");
  });

  it("updates collapsed paste content metadata and removes paste when cleared", () => {
    createRoot((dispose) => {
      try {
        const pasteCollapse = createPasteCollapse();
        const raw = Array.from({ length: 12 }, (_, idx) => `line ${idx + 1}`).join("\n");
        let prevented = false;
        const handled = pasteCollapse.handleTextPaste({
          clipboardData: { getData: () => raw },
          preventDefault: () => {
            prevented = true;
          },
        } as unknown as ClipboardEvent);

        assertEqual(handled, true);
        assertEqual(prevented, true);
        assertEqual(pasteCollapse.pastes().length, 1);
        const pasteID = pasteCollapse.pastes()[0].id;
        assertEqual(pasteCollapse.pastes()[0].lines, 12);
        assertEqual(pasteCollapse.pastes()[0].preview, "line 1");

        const edited = "redacted header\nsecond line\nthird line";
        pasteCollapse.updatePaste(pasteID, edited);
        assertEqual(pasteCollapse.pastes().length, 1);
        assertEqual(pasteCollapse.pastes()[0].id, pasteID);
        assertEqual(pasteCollapse.pastes()[0].lines, 3);
        assertEqual(pasteCollapse.pastes()[0].chars, edited.length);
        assertEqual(pasteCollapse.pastes()[0].preview, "redacted header");
        assertEqual(
          pasteCollapse.expandIntoPrompt("please review"),
          `${edited}\n\nplease review`
        );

        pasteCollapse.updatePaste(pasteID, "   \n\t  ");
        assertEqual(pasteCollapse.pastes().length, 0);
        assertEqual(pasteCollapse.expandIntoPrompt("please review"), "please review");
      } finally {
        dispose();
      }
    });
  });

  it("tracks frecency prompts with eligibility filters, decay, and project affinity", () => {
    const cjkBase = "\u8dd1\u4e00\u4e0b\u6d4b\u8bd5";
    const cjkWithPeriod = `${cjkBase}\u3002`;
    assertEqual(normalizeReusablePrompt(cjkWithPeriod), cjkBase);
    assertEqual(normalizeReusablePrompt("  Run   tests!  "), "run tests");
    assertEqual(normalizeReusablePrompt("a"), null);
    assertEqual(normalizeReusablePrompt("line 1\nline 2"), null);
    assertEqual(normalizeReusablePrompt("/verify all"), null);
    assertEqual(normalizeReusablePrompt("check @src/app.ts"), null);
    assertEqual(normalizeReusablePrompt("open https://example.com"), null);
    assertEqual(normalizeReusablePrompt("read /Users/alice/secret.txt"), null);
    assertEqual(normalizeReusablePrompt("Bearer eyJhbGciOiJIUzI1NiJ9"), null);
    assertEqual(normalizeReusablePrompt("api_key=abc1234567890"), null);
    assertEqual(normalizeReusablePrompt("sk-1234567890abcdef123456"), null);
    assertEqual(normalizeReusablePrompt("x".repeat(81)), null);

    const day0 = 1_700_000_000_000;
    let entries: PromptFrecencyEntry[] = [];
    // Non-consecutive sends across turns accumulate to 3 and become eligible
    entries = updateFrecencyEntries(entries, "run unit tests", { directory: "/repo-a", now: day0 });
    entries = updateFrecencyEntries(entries, "review today diff", { directory: "/repo-a", now: day0 + 1000 });
    entries = updateFrecencyEntries(entries, "run unit tests.", { directory: "/repo-a", now: day0 + 2000 });
    assertEqual(rankFrequentPromptCompletion(entries, "run ", { directory: "/repo-a", now: day0 + 3000 }), null);
    entries = updateFrecencyEntries(entries, "run unit tests", { directory: "/repo-a", now: day0 + 4000 });

    const hit = rankFrequentPromptCompletion(entries, "run ", { directory: "/repo-a", now: day0 + 5000 });
    assertEqual(hit?.text, "run unit tests");
    assertEqual(hit?.suffix, "unit tests");
    assertEqual(hit?.count, 3);

    // Dismissed normalized prompt is suppressed
    assertEqual(
      rankFrequentPromptCompletion(entries, "run ", {
        directory: "/repo-a",
        now: day0 + 5000,
        dismissed: new Set([hit!.normalized]),
      }),
      null
    );

    // Project affinity prefers the prompt frequently used in the active directory on equal recency/count
    for (let i = 0; i < 3; i++) {
      entries = updateFrecencyEntries(entries, "run integration check", { directory: "/repo-b", now: day0 + 4000 });
    }
    assertEqual(
      rankFrequentPromptCompletion(entries, "run ", { directory: "/repo-a", now: day0 + 5000 })?.text,
      "run unit tests"
    );
    assertEqual(
      rankFrequentPromptCompletion(entries, "run ", { directory: "/repo-b", now: day0 + 5000 })?.text,
      "run integration check"
    );

    // Time decay lets a fresher 3x prompt beat a stale 4x prompt, and >30d entries expire
    const staleNow = day0 + FRECENCY_HALF_LIFE_MS;
    entries = updateFrecencyEntries(entries, "run unit tests", { directory: "/repo-a", now: day0 + 4001 });
    for (let i = 0; i < 3; i++) {
      entries = updateFrecencyEntries(entries, "run e2e suite", { directory: "/repo-a", now: staleNow });
    }
    assertEqual(
      rankFrequentPromptCompletion(entries, "run ", { directory: "/repo-a", now: staleNow })?.text,
      "run e2e suite"
    );
    assertEqual(
      rankFrequentPromptCompletion(entries, "run ", { directory: "/repo-a", now: staleNow + FRECENCY_MAX_AGE_MS + 1 }),
      null
    );

    // Prefix matching handles case differences while returning the exact remaining suffix
    let enEntries: PromptFrecencyEntry[] = [];
    for (let i = 0; i < 3; i++) {
      enEntries = updateFrecencyEntries(enEntries, "Run full verification", { now: day0 });
    }
    const enHit = rankFrequentPromptCompletion(enEntries, "run f", { now: day0 + 10 });
    assertEqual(enHit?.text, "Run full verification");
    assertEqual(enHit?.suffix, "ull verification");
    assertEqual(rankFrequentPromptCompletion(enEntries, "r", { now: day0 + 10 }), null);
    assertEqual(rankFrequentPromptCompletion(enEntries, "/run", { now: day0 + 10 }), null);
    assertEqual(rankFrequentPromptCompletion(enEntries, "  run", { now: day0 + 10 }), null);

    // Single CJK character triggers immediately while single ASCII character waits for >=2 chars
    let cjkEntries: PromptFrecencyEntry[] = [];
    for (let i = 0; i < 3; i++) {
      cjkEntries = updateFrecencyEntries(cjkEntries, cjkBase, { now: day0 });
    }
    assertEqual(rankFrequentPromptCompletion(cjkEntries, cjkBase.slice(0, 1), { now: day0 + 10 })?.text, cjkBase);
  });

  it("prioritizes autocomplete and busy-stop before ghost completion shortcuts", () => {
    const ghost = { normalized: "run unit tests", text: "run unit tests", suffix: "unit tests", count: 4 };
    const makeKey = (key: string, extra: Partial<KeyboardEvent> = {}) => {
      let prevented = false;
      const ev = {
        key,
        keyCode: 0,
        isComposing: false,
        shiftKey: false,
        metaKey: false,
        ctrlKey: false,
        altKey: false,
        preventDefault: () => {
          prevented = true;
        },
        ...extra,
      } as KeyboardEvent;
      return { ev, isPrevented: () => prevented };
    };

    const events: string[] = [];
    let autocompleteActive = true;
    let busy = true;
    let steerCapable = true;
    let queuedEditActive = false;
    const handler = createComposerKeyDownHandler<string>({
      isComposing: () => false,
      hasAutocomplete: () => autocompleteActive,
      getAutocompleteSuggestions: () => (autocompleteActive ? ["cmd"] : []),
      getAutocompleteIndex: () => 0,
      setAutocompleteIndex: () => {},
      applyAutocomplete: (item) => events.push(`ac:${item}`),
      resetAutocomplete: () => events.push("ac:reset"),
      getGhostSuggestion: () => ghost,
      acceptGhostSuggestion: (s) => events.push(`ghost:accept:${s.text}`),
      dismissGhostSuggestion: (n) => events.push(`ghost:dismiss:${n}`),
      cancelQueuedEdit: () => {
        if (!queuedEditActive) return false;
        queuedEditActive = false;
        events.push("queued:cancel");
        return true;
      },
      isBusy: () => busy,
      canSteer: () => steerCapable,
      onStop: () => events.push("stop"),
      navigateHistory: () => null,
      applyHistoryText: () => {},
      getSendShortcut: () => "enter",
      onSend: () => events.push("send"),
      onQueueSend: () => events.push("queue"),
      onSteerSend: () => events.push("steer"),
    });

    // Autocomplete wins Tab over ghost suggestion
    const tab1 = makeKey("Tab");
    handler(tab1.ev);
    assertEqual(tab1.isPrevented(), true);
    assertDeepEqual(events, ["ac:cmd"]);

    // Without autocomplete, Tab and ArrowRight accept ghost suggestion
    autocompleteActive = false;
    const tab2 = makeKey("Tab");
    handler(tab2.ev);
    const right = makeKey("ArrowRight");
    handler(right.ev);
    assertEqual(tab2.isPrevented(), true);
    assertEqual(right.isPrevented(), true);
    assertDeepEqual(events, ["ac:cmd", "ghost:accept:run unit tests", "ghost:accept:run unit tests"]);

    // Escape stops busy task before dismissing ghost suggestion, and dismisses ghost when idle
    const escBusy = makeKey("Escape");
    handler(escBusy.ev);
    assertEqual(escBusy.isPrevented(), true);
    busy = false;
    const escIdle = makeKey("Escape");
    handler(escIdle.ev);
    assertEqual(escIdle.isPrevented(), true);
    assertDeepEqual(events, ["ac:cmd", "ghost:accept:run unit tests", "ghost:accept:run unit tests", "stop", "ghost:dismiss:run unit tests"]);

    // Busy Enter queues by default; Alt+Enter steers only when canSteer() is true; idle Enter sends
    busy = true;
    handler(makeKey("Enter").ev);
    handler(makeKey("Enter", { altKey: true }).ev);
    steerCapable = false;
    handler(makeKey("Enter", { altKey: true }).ev);
    busy = false;
    handler(makeKey("Enter").ev);
    assertDeepEqual(events.slice(-4), ["queue", "steer", "queue", "send"]);

    // Clearing prompt history clears frecency suggestions as well
    createRoot((dispose) => {
      try {
        clearLocalPromptHistory();
        const history = createPromptHistory(() => "ses_1", () => "/proj");
        for (let i = 0; i < 3; i++) history.recordPrompt("check release artifacts");
        assertEqual(history.suggestCompletion("check ")?.suffix, "release artifacts");
        clearLocalPromptHistory();
        assertEqual(history.suggestCompletion("check "), null);
      } finally {
        dispose();
      }
    });
  });
});