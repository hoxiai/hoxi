import { render } from "solid-js/web";
import ApprovalDockStack from "../components/approval/ApprovalDockStack";
import ApprovalGateCard from "../components/approval/ApprovalGateCard";
import { formatApprovalCountdown } from "../components/approval/ApprovalCardPreviews";
import { ProjectGrantsSection } from "../components/settings/ProjectGrantsSection";
import QuickApprovalPopover, {
  closeQuickApprovalPopover,
  isQuickApprovalPopoverOpen,
  openQuickApprovalPopover,
} from "../components/approval/QuickApprovalPopover";
import { t } from "../i18n";
import { hoxiAPI } from "../services/api";
import {
  deleteCachedProjectSessions,
  indexSession,
  setCachedProjectSessions,
  setLeftNavOpen,
  setWorkspace,
  workspace,
} from "../store/workspace";
import type { PermissionRequest } from "../services/sse-types";
import "../styles.css";

function check(condition: unknown, message: string): asserts condition {
  if (!condition) throw new Error(message);
}

const frame = () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));

function request(id: string, command: string, patterns: string[] = [command]): PermissionRequest {
  return {
    id,
    sessionID: "ses_approval_card",
    permission: "bash",
    patterns,
    metadata: { command, source: id.startsWith("per_rnr_") ? "claude-code" : "opencode" },
    always: [command],
  };
}

function buttonLabels(el: HTMLElement): string[] {
  return Array.from(el.querySelectorAll("button")).map((b) => (b.textContent ?? "").trim());
}

function repeatedDiscovery(id: string, input: unknown): PermissionRequest {
  return {
    id,
    sessionID: "ses_approval_card",
    permission: "doom_loop",
    patterns: ["mcp_list_tools"],
    always: ["mcp_list_tools"],
    metadata: { tool: "mcp_list_tools", input },
    expiresAt: Date.now() + 600_000,
  };
}

/**
 * Real DOM regression; run with `npm run test:approval-card` (Chrome required).
 * The card offers "always" only when the gate keeps the grant: an opaque
 * command shows why it asks every time instead of a button the gate ignores.
 */
export async function runBrowserTest(): Promise<string[]> {
  // This page must never reach a backend.
  window.fetch = async () => new Response("{}", { headers: { "Content-Type": "application/json" } });
  const results: string[] = [];
  const hint = t("approval.sessionGrantUnavailableOpaque");
  const rulesPrefix = t("approval.autoApproveRules", { count: "§" }).split("§")[0].trim();
  const inline = request("per_rnr_card_inline_class", "node -e 'require(\"fs\").writeFileSync(\"out.txt\", \"ok\")'");
  const scoped = request("per_card_scoped", "node smoke.mjs");
  const scenarios: Array<{ name: string; req: PermissionRequest; always: string | null; hint: boolean; ruleAllow?: boolean; text?: string }> = [
    { name: "runner opaque command", req: request("per_rnr_card_opaque", 'bash -c "$X"'), always: null, hint: true },
    {
      name: "runner command full trust reduces",
      req: request("per_rnr_card_inline", "python3 -c 'print(1)'"),
      always: t("approval.allowSessionCommand"),
      hint: false,
    },
    {
      name: "runner destructive command",
      req: request("per_rnr_card_rm", "rm -rf build"),
      always: null,
      hint: false,
      text: t("approval.sessionGrantUnavailableRisk"),
    },
    {
      name: "eligible inline script names its session grant",
      req: { ...inline, metadata: { ...inline.metadata, hoxiGrantClasses: ["inline-script"] } },
      always: t("approval.allowSessionInlineScript"),
      hint: false,
    },
    {
      name: "path-scope approval cannot be saved even if a class is present",
      req: { ...scoped, metadata: { ...scoped.metadata, hoxiApprovalOnceReason: "path_scope", hoxiGrantClasses: ["inline-script"] } },
      always: null,
      hint: false,
      ruleAllow: false,
      text: t("approval.sessionGrantUnavailablePathScope"),
    },
    {
      name: "OpenCode opaque command judged as one command",
      req: request("per_card_oc_opaque", "env | grep -i token", ["env", "grep -i token"]),
      always: null,
      hint: true,
      ruleAllow: false,
    },
    {
      name: "OpenCode plain command",
      req: request("per_card_oc_plain", "git status"),
      always: t("approval.allowAlways"),
      hint: false,
      ruleAllow: true,
    },
    {
      name: "OpenCode protected file edit",
      req: {
        id: "per_card_oc_skill",
        sessionID: "ses_approval_card",
        permission: "edit",
        patterns: [".agents/skills/ship/deploy.sh"],
        metadata: { filepath: "/repo/.agents/skills/ship/deploy.sh", hoxiGrantClasses: ["file:/repo/.agents/skills/ship/deploy.sh"] },
        always: ["*"],
      },
      always: t("approval.allowSessionFile"),
      hint: false,
    },
    {
      name: "OpenCode protected file edit Go does not grant",
      req: {
        id: "per_card_oc_git",
        sessionID: "ses_approval_card",
        permission: "edit",
        patterns: [".git/config"],
        metadata: { filepath: "/repo/.git/config" },
        always: ["*"],
      },
      always: null,
      hint: false,
    },
    {
      name: "Desktop computer input offers one-click continuous input for granted app",
      req: {
        id: "per_rnr_computer_click",
        sessionID: "ses_approval_card",
        directory: "/repo",
        permission: "hoxi_computer",
        patterns: ['Fixture {"action":"click"}'],
        metadata: {
          tool: "hoxi_computer",
          app: "Fixture",
          appID: "1:1",
          args: '{"action":"click","elementID":41}',
          destructive: true,
          desktopOnly: true,
        },
        always: [],
      },
      always: t("approval.allowComputerContinuousApp", { app: "Fixture" }),
      hint: false,
    },
    {
      name: "production SSH test stays once-only and never offers session grant",
      req: {
        id: "per_rnr_prod_ssh_test",
        sessionID: "ses_approval_card",
        permission: "tool",
        patterns: ["hoxi_data"],
        always: [],
        metadata: {
          tool: "hoxi_data",
          productionSSH: true,
          explicitAsk: true,
          args: JSON.stringify({ action: "test", profile: "prod-edge" }),
        },
      },
      always: null,
      hint: false,
      text: t("approval.sessionGrantUnavailableProductionSSH"),
    },
    {
      name: "explicit once-only bash rule hides session grant button",
      req: {
        id: "per_rnr_explicit_bash",
        sessionID: "ses_approval_card",
        permission: "bash",
        patterns: ["git status"],
        always: [],
        metadata: {
          command: "git status",
          explicitAsk: true,
          explicitAskOnceOnly: true,
          hoxiApprovalReason: "explicit_project_rule",
        },
      },
      always: null,
      hint: false,
      text: t("approval.sessionGrantUnavailableExplicitRule"),
    },
  ];
  for (const s of scenarios) {
    const el = document.createElement("div");
    el.dataset.scenario = s.name;
    el.style.width = "560px";
    el.style.margin = "12px";
    document.body.appendChild(el);
    render(() => <ApprovalGateCard request={s.req} />, el);
    await frame();
    const labels = buttonLabels(el);
    check(labels.some((l) => l.includes(t("approval.allowOnce"))), `${s.name}: allow once is missing`);
    const offered = labels.some(
      (l) =>
        l.includes(t("approval.allowSessionCommand")) ||
        l.includes(t("approval.allowAlways")) ||
        l.includes(t("approval.allowSessionInlineScript")) ||
        l.includes(t("approval.allowSessionFile"))
    );
    if (s.always) {
      check(labels.some((l) => l.includes(s.always ?? "")), `${s.name}: expected "${s.always}" in ${JSON.stringify(labels)}`);
    } else {
      check(!offered, `${s.name}: a session grant the gate drops is offered: ${JSON.stringify(labels)}`);
    }
    check((el.textContent ?? "").includes(hint) === s.hint, `${s.name}: opaque hint shown=${!s.hint}`);
    if (s.text) check((el.textContent ?? "").includes(s.text), `${s.name}: missing one-time approval explanation`);
    if (s.ruleAllow !== undefined) {
      // The rule list's allow also replies "always", so it follows the same gate.
      const toggle = Array.from(el.querySelectorAll("button")).find((b) => (b.textContent ?? "").trim().startsWith(rulesPrefix));
      check(toggle, `${s.name}: rule list toggle is missing`);
      toggle.click();
      await frame();
      const exact = buttonLabels(el);
      check(exact.includes(t("approval.ruleAlwaysDeny")), `${s.name}: deny rule is missing`);
      check(exact.includes(t("approval.ruleAlwaysAllow")) === s.ruleAllow, `${s.name}: allow rule shown=${!s.ruleAllow}`);
    }
    results.push(s.always ? `${s.name} offers "${s.always}"` : `${s.name} offers no session grant${s.hint ? " and says why" : ""}`);
  }
  const tool = { id: "b".repeat(64), directory: "/repo", executable: "tools/sdk/bin/flutter", kind: "project_sdk" as const, action: "test" };
  const dev = request("per_rnr_dev", 'sdk=tools/sdk; "$sdk/bin/flutter" test --no-pub');
  dev.directory = tool.directory;
  dev.metadata.hoxiDevelopmentGrant = tool;
  dev.metadata.hoxiApprovalReason = tool.kind;
  const elDev = document.createElement("div");
  document.body.appendChild(elDev);
  const originalFetch = window.fetch;
  const calls: string[] = [];
  let saved = false;
  window.fetch = async (input, init) => {
    const path = String(input);
    if (!path.includes("/permission/project-grants")) return new Response("{}");
    if (init?.method === "POST") {
      calls.push(`${path} ${init.body}`);
      saved = true;
      return new Response("true");
    }
    if (init?.method === "DELETE") {
      calls.push(path);
      saved = false;
    }
    return new Response(JSON.stringify(saved ? [tool] : []));
  };
  const disposeDev = render(() => <><ApprovalGateCard request={dev} /><ProjectGrantsSection /></>, elDev);
  try {
    await frame();
    const click = (label: string) => {
      const button = Array.from(elDev.querySelectorAll("button")).find((b) => b.textContent?.trim() === label);
      check(button, `missing ${label}`);
      button.click();
    };
    check(buttonLabels(elDev).includes(t("approval.developmentSession")) && !elDev.textContent?.includes(hint), "wrong development grant options");
    check(elDev.textContent?.includes(t("approval.reasonProjectSDK")) && elDev.textContent.includes(tool.executable), "missing SDK scope");
    click(t("approval.developmentProject"));
    const dialog = document.querySelector('[role="dialog"]');
    check(dialog?.textContent?.includes(t("approval.developmentRisk")), "missing persistence warning");
    dialog?.querySelector("button")?.click();
    await frame();
    check(!calls.length, "cancel wrote a grant");
    click(t("approval.developmentProject"));
    document.querySelector<HTMLButtonElement>('[role="dialog"] button:last-child')?.click();
    await frame();
    check(calls[0]?.includes("directory=%2Frepo") && calls[0]?.includes('"scope":"project"') && !calls[0]?.includes(tool.executable), "wrong project grant payload");
    click(t("approval.revokeGrant"));
    await frame();
    check(calls[1]?.includes(tool.id) && elDev.textContent?.includes(t("approval.developmentEmpty")), "project grant not removed");
    results.push("Development grants show scope, require project consent, and support revocation");
  } finally {
    disposeDev();
    elDev.remove();
    window.fetch = originalFetch;
  }
  const cursor = "opaque-cursor-value";
  const credential = "fixture-secret-value";
  const allServers = t("approval.doomLoopMcpAllServers");
  const specificServer = t("approval.doomLoopMcpTargeted");
  const server = "docs-prod";
  const loopCases: { input: unknown; scope: string | null; paginated: boolean; openCode?: boolean }[] = [
    { input: {}, scope: allServers, paginated: false },
    { input: { ſerver: server, Cursor: cursor, token: credential }, scope: specificServer, paginated: true },
    { input: { server: credential }, scope: specificServer, paginated: false },
    { input: { server: "\u0085" }, scope: allServers, paginated: false },
    { input: { server: "\ufeff" }, scope: specificServer, paginated: false },
    { input: { cursor }, scope: null, paginated: false },
    { input: {}, scope: allServers, paginated: false, openCode: true },
  ];
  for (const { input, scope, paginated, openCode } of loopCases) {
    const el = document.createElement("div");
    document.body.appendChild(el);
    const req = repeatedDiscovery(openCode ? "per_oc_mcp_loop" : "per_rnr_mcp_loop", input);
    const dispose = render(() => <ApprovalGateCard request={req} />, el);
    try {
      await frame();
      const text = el.textContent ?? "";
      check(text.includes(t("approval.doomLoopBadge")) && !text.includes(t("approval.highRiskBadge")), "repeat guard has the wrong badge");
      check(text.includes(t("approval.doomLoopNotice", { tool: "mcp_list_tools" })), "repeat reason is missing");
      check(![cursor, credential, server].some((value) => text.includes(value)), "repeat preview leaked raw input");
      check(text.includes(t("approval.doomLoopMcpHasCursor")) === paginated, "repeat preview misreported pagination");
      check([allServers, specificServer].every((label) => text.includes(label) === (label === scope)), "wrong MCP repeat scope");
      const countdown = el.querySelector(".tabular-nums")?.textContent ?? "";
      const expectedNear = formatApprovalCountdown(600);
      const expectedPrev = formatApprovalCountdown(599);
      check(countdown === expectedNear || countdown === expectedPrev, `expiry countdown mismatch: ${countdown}`);
      const labels = buttonLabels(el);
      check(labels.includes(t("approval.allowOnce")) && labels.includes(`${t("approval.reject")}…`), "repeat guard lost a reply option");
      check(labels.includes(t("approval.doomLoopSkipSession")) === !openCode && !labels.includes(t("approval.allowAlways")), "repeat grant scope is misleading");
      check(Array.from(el.querySelectorAll("button")).some((button) => button.title === t("approval.doomLoopSkipScope")) === !openCode, "repeat grant scope explanation mismatch");
    } finally {
      dispose();
      el.remove();
    }
  }
  results.push("MCP repeat guard shows scoped previews without leaking raw parameters and keeps the approval options");

  setWorkspace("sessions", [{ id: "ses_patch", title: "Patch", directory: "/project-a", time: { created: 1, updated: 1 } }]);
  for (const mode of ["local", "isolated"]) {
    const el = document.createElement("div");
    document.body.appendChild(el);
    const req: PermissionRequest = {
      id: "per_rnr_patch", sessionID: "ses_patch", permission: "edit", patterns: ["/project-b/file"], always: [],
      metadata: {tool: "apply_patch", nativePatchReason: "patch_external", patchWorkspace: mode, filepath: "/project-b/file", patchRemoves: true, args: {patch: "*** Delete File: ../project-b/file\n"}},
    };
    const dispose = render(() => <ApprovalGateCard request={req} />, el);
    await frame();
    check(el.textContent?.includes(t(mode === "local" ? "approval.patchOutsideWorkspace" : "approval.patchOutsideWorktree")), "missing patch scope reason");
    check(el.textContent?.includes(t("approval.patchRemovesFile")), "missing secondary removal reason");
    check(el.querySelector("details pre")?.textContent === req.metadata.args.patch, "patch preview is not exact");
    const action = Array.from(el.querySelectorAll("button")).find((b) => b.textContent === t("approval.managePatchFolders"));
    check(Boolean(action) === (mode === "local"), "wrong workspace action");
    if (action) {
      action.click();
      check(workspace.workspaceModalMode === "edit" && workspace.editingWorkspaceDir === "/project-a", "must edit the requesting workspace, not the patch target");
    }
    check(!buttonLabels(el).includes(t("approval.allowAlways")), "patch must not offer a misleading grant");
    dispose();
    el.remove();
    results.push(`${mode} patch explains workspace boundary`);
  }
  const multi = document.createElement("div");
  document.body.appendChild(multi);
  const files = ["/repo/.agents/skills/a.md", "/repo/.agents/skills/b.md"];
  const dispose = render(() => <ApprovalGateCard request={{id: "per_rnr_multi", sessionID: "ses_patch", permission: "edit", always: [], patterns: files,
    metadata: {tool: "apply_patch", nativePatchReason: "patch_protected", args: {patch: "text"}, hoxiGrantClasses: files.map((f) => `file:${f}`)},
  }} />, multi);
  await frame();
  check(buttonLabels(multi).includes(t("approval.allowSessionFiles", {count: 2})), "multi-file grant used a singular label");
  check(files.every((f) => Array.from(multi.querySelectorAll("li")).some((row) => row.textContent?.includes(f))), "grant paths not visible");
  dispose(); multi.remove();
  results.push("multi-file grant shows count and exact scope");

  // Multi-file external patch groups shared directory cleanly without gluing filepath onto reason text
  const extFiles = [
    "/Users/dev/code/commerce-app/plugins/app/Wechat/Service/Payment/AutoChargeService.php",
    "/Users/dev/code/commerce-app/plugins/app/Wechat/Tests/AutoChargeTest.php",
    "/Users/dev/code/commerce-app/plugins/app/Wechat/CONTRACTS.md",
  ];
  const extPatchText = [
    "*** Begin Patch",
    "*** Update File: ../commerce-app/plugins/app/Wechat/CONTRACTS.md",
    "@@",
    "-old",
    "+new",
    "+more",
    "*** End Patch",
  ].join("\n");
  const extEl = document.createElement("div");
  document.body.appendChild(extEl);
  const disposeExt = render(
    () => (
      <ApprovalGateCard
        request={{
          id: "per_rnr_ext_group",
          sessionID: "ses_patch",
          permission: "edit",
          patterns: extFiles,
          always: [],
          metadata: {
            tool: "apply_patch",
            nativePatchReason: "patch_external",
            patchWorkspace: "local",
            filepath: extFiles[2],
            args: { patch: extPatchText },
          },
        }}
      />
    ),
    extEl
  );
  try {
    await frame();
    const list = extEl.querySelector<HTMLElement>('[data-approval-file-list="true"]');
    check(list, "grouped file list card is missing");
    check(
      list.textContent?.includes("/Users/dev/code/commerce-app/plugins/app/Wechat"),
      "shared parent directory missing from file list header"
    );
    check(
      list.textContent?.includes(t("approval.patchFileCountPlural", { count: 3 })),
      "file count badge missing"
    );
    check(
      list.textContent?.includes("AutoChargeService.php") &&
        list.textContent?.includes("Service/Payment") &&
        list.textContent?.includes("AutoChargeTest.php") &&
        list.textContent?.includes("CONTRACTS.md"),
      "grouped file rows missing filename or relative subdir"
    );
    const reasonParagraph = extEl.querySelector("p");
    check(
      reasonParagraph && !reasonParagraph.textContent?.includes(extFiles[2]),
      "reason paragraph must not concatenate filepath already shown in target list"
    );
    check(extEl.querySelector("details pre")?.textContent === extPatchText, "colorized patch preview altered exact patch text");
    check(
      extEl.querySelector("details summary")?.textContent?.includes("+2") &&
        extEl.querySelector("details summary")?.textContent?.includes("-1"),
      "patch disclosure summary missing diff line counts"
    );
    results.push("multi-file external patch groups shared directory and preserves exact patch text");
  } finally {
    disposeExt();
    extEl.remove();
  }

  // Multi-file protected patch highlights the specific file that triggered the gate
  const protEl = document.createElement("div");
  document.body.appendChild(protEl);
  const disposeProt = render(
    () => (
      <ApprovalGateCard
        request={{
          id: "per_rnr_prot_trigger",
          sessionID: "ses_patch",
          permission: "edit",
          patterns: ["/repo/src/app.ts", "/repo/.git/config"],
          always: [],
          metadata: {
            tool: "apply_patch",
            nativePatchReason: "patch_protected",
            filepath: "/repo/.git/config",
            args: { patch: "*** Update File: .git/config\n" },
          },
        }}
      />
    ),
    protEl
  );
  try {
    await frame();
    const rows = Array.from(protEl.querySelectorAll('[data-approval-file-list="true"] li'));
    check(rows.length === 2, "expected 2 grouped file rows");
    const triggeredRow = rows.find((r) => r.textContent?.includes("config"));
    check(
      triggeredRow?.textContent?.includes(t("approval.patchTriggerBadge")),
      "protected file row missing triggered badge"
    );
    results.push("multi-file protected patch highlights triggering file");
  } finally {
    disposeProt();
    protEl.remove();
  }

  // Isolated worktree edit to configured sibling workspace folder offers workspace-dir session grant
  const sibEl = document.createElement("div");
  document.body.appendChild(sibEl);
  const sibRoot = "/Users/dev/code/hoxi/sibling-app";
  const disposeSib = render(() => <ApprovalGateCard request={{
    id: "per_rnr_sib_edit",
    sessionID: "ses_patch",
    permission: "tool",
    patterns: ["edit"],
    always: ["edit"],
    metadata: {
      tool: "edit",
      externalDirectory: true,
      externalEditScope: "isolated_workspace_folder",
      workspaceFolderRoot: sibRoot,
      filepath: `${sibRoot}/admin/src/hooks/useUser.ts`,
      args: JSON.stringify({ filePath: `${sibRoot}/admin/src/hooks/useUser.ts`, oldString: "a", newString: "b" }, null, 2),
      hoxiGrantClasses: [`workspace-dir:${sibRoot}`],
    },
  }} />, sibEl);
  await frame();
  check(sibEl.textContent?.includes(t("approval.reasonExternalWorkspaceFolderEdit")), "missing isolated sibling edit reason");
  check(buttonLabels(sibEl).includes(t("approval.allowSessionWorkspaceDir", { name: "sibling-app" })), "missing workspace-dir grant button");
  check(!buttonLabels(sibEl).includes(t("approval.allowSessionToolCall")), "must not show broken exact-call always button");
  check(Array.from(sibEl.querySelectorAll("li")).some((row) => row.textContent?.includes(sibRoot)), "missing workspace-dir scope path");
  disposeSib(); sibEl.remove();
  results.push("isolated sibling workspace edit offers workspace-dir session grant");

  // Isolated worktree edit outside configured workspace folders offers once-only with clear reason
  const outEl = document.createElement("div");
  document.body.appendChild(outEl);
  const disposeOut = render(() => <ApprovalGateCard request={{
    id: "per_rnr_out_edit",
    sessionID: "ses_patch",
    permission: "tool",
    patterns: ["edit"],
    always: ["edit"],
    metadata: {
      tool: "edit",
      externalDirectory: true,
      externalEditScope: "isolated",
      filepath: "/outside/file.ts",
      args: JSON.stringify({ filePath: "/outside/file.ts", oldString: "a", newString: "b" }, null, 2),
    },
  }} />, outEl);
  await frame();
  check(outEl.textContent?.includes(t("approval.reasonExternalWorktreeEdit")), "missing isolated outside edit reason");
  check(outEl.textContent?.includes(t("approval.sessionGrantUnavailableExternalEdit")), "missing once-only external edit hint");
  check(!buttonLabels(outEl).includes(t("approval.allowSessionToolCall")), "outside edit must not offer exact-call always");
  disposeOut(); outEl.remove();
  results.push("isolated unconfigured external edit stays once-only without misleading always button");

  // Isolated apply_patch targeting sibling workspace folder shows grant prompt only when Go offered classes
  for (const grantable of [true, false]) {
    const pEl = document.createElement("div");
    document.body.appendChild(pEl);
    const disposeP = render(() => <ApprovalGateCard request={{
      id: grantable ? "per_rnr_sib_patch_yes" : "per_rnr_sib_patch_no",
      sessionID: "ses_patch",
      permission: "edit",
      patterns: [`${sibRoot}/a.ts`],
      always: [],
      metadata: {
        tool: "apply_patch",
        nativePatchReason: "patch_external",
        patchWorkspace: "isolated",
        externalEditScope: "isolated_workspace_folder",
        filepath: `${sibRoot}/a.ts`,
        args: { patch: "*** Update File: a.ts\n" },
        ...(grantable ? { hoxiGrantClasses: [`workspace-dir:${sibRoot}`] } : {}),
      },
    }} />, pEl);
    await frame();
    if (grantable) {
      check(pEl.textContent?.includes(t("approval.patchOutsideWorktreeWorkspaceFolder")), "grantable sibling patch missing grantable reason");
      check(buttonLabels(pEl).includes(t("approval.allowSessionWorkspaceDir", { name: "sibling-app" })), "grantable sibling patch missing grant button");
    } else {
      check(pEl.textContent?.includes(t("approval.reasonExternalWorkspaceFolderEdit")), "non-grantable sibling patch missing accurate reason");
      check(!pEl.textContent?.includes(t("approval.patchOutsideWorktreeWorkspaceFolder")), "non-grantable sibling patch must not promise grant button below");
      check(!buttonLabels(pEl).includes(t("approval.allowSessionWorkspaceDir", { name: "sibling-app" })), "non-grantable sibling patch must not show grant button");
    }
    disposeP(); pEl.remove();
  }
  results.push("isolated sibling apply_patch adapts reason copy to grant availability");

  // QuickApprovalPopover: in-place background review without leaving active session
  const anchor = document.createElement("button");
  anchor.textContent = "Pending Approvals Anchor";
  anchor.style.position = "fixed";
  anchor.style.left = "12px";
  anchor.style.top = "48px";
  anchor.style.width = "220px";
  anchor.style.height = "32px";
  document.body.appendChild(anchor);
  const host = document.createElement("div");
  document.body.appendChild(host);

  const repliedCalls: Array<{ id: string; mode: string; dir?: string }> = [];
  const origReplyPermission = hoxiAPI.replyPermission;
  const origListAudit = hoxiAPI.listApprovalAudit;
  hoxiAPI.replyPermission = async (id, mode, dir) => {
    repliedCalls.push({ id, mode, dir });
  };
  hoxiAPI.listApprovalAudit = async () => [];

  setLeftNavOpen(true);
  setWorkspace({
    rootDir: "/repo-current",
    activeSessionID: "ses_current",
    workspaceModalMode: null,
    sessions: [
      { id: "ses_current", title: "Active Work", directory: "/repo-current", surface: "code", time: { created: 1, updated: 1 } },
    ],
  });
  indexSession({ id: "ses_bg_review", title: "Background Build", directory: "/repo-bg", surface: "code", time: { created: 1, updated: 1 } });
  setCachedProjectSessions("/repo-bg", [
    { id: "ses_bg_review", title: "Background Build", directory: "/repo-bg", surface: "code", time: { created: 1, updated: 1 } },
  ]);

  const bgSafe: PermissionRequest = {
    id: "per_rnr_bg_safe",
    sessionID: "ses_bg_review",
    directory: "/repo-bg",
    surface: "code",
    permission: "bash",
    patterns: ["curl https://example.com"],
    metadata: { command: "curl https://example.com", source: "claude-code" },
    always: ["curl https://example.com"],
  };
  const bgDestructive: PermissionRequest = {
    id: "per_rnr_bg_rm",
    sessionID: "ses_bg_review",
    directory: "/repo-bg",
    surface: "code",
    permission: "bash",
    patterns: ["rm -rf build"],
    metadata: { command: "rm -rf build", source: "claude-code" },
    always: ["rm -rf build"],
  };
  setWorkspace("pendingPermissions", [bgSafe, bgDestructive]);
  setWorkspace("pendingQuestions", [
    {
      id: "que_bg_choice",
      sessionID: "ses_bg_review",
      directory: "/repo-bg",
      surface: "code",
      questions: [
        {
          question: "Pick deploy strategy?",
          header: "Deploy",
          options: [{ label: "Blue/Green", description: "" }, { label: "Canary", description: "" }],
        },
      ],
    },
  ]);

  const disposePopover = render(() => <QuickApprovalPopover />, host);
  try {
    openQuickApprovalPopover(anchor, { surface: "code", unfocusedOnly: true });
    await frame();
    await frame();

    const dialog = () => document.querySelector<HTMLElement>('[data-quick-approval-popover="true"]');
    check(dialog(), "quick approval popover did not mount");
    check(dialog()!.textContent?.includes("repo-bg"), "popover missing project name");
    check(dialog()!.textContent?.includes("Background Build"), "popover missing session title");
    check(dialog()!.textContent?.includes("curl https://example.com"), "popover missing first command");
    check(dialog()!.textContent?.includes("1 / 3"), "popover missing 1 / 3 pager");

    // Prepending a new permission must NOT drift the item currently under review.
    const bgPrepended: PermissionRequest = {
      id: "per_rnr_bg_new",
      sessionID: "ses_bg_review",
      directory: "/repo-bg",
      surface: "code",
      permission: "bash",
      patterns: ["sudo reboot"],
      metadata: { command: "sudo reboot", source: "claude-code" },
      always: [],
    };
    const bgLoop: PermissionRequest = {
      ...repeatedDiscovery("per_rnr_bg_mcp_loop", {}),
      sessionID: "ses_bg_review",
      directory: "/repo-bg",
      surface: "code",
    };
    setWorkspace("pendingPermissions", [bgPrepended, bgSafe, bgDestructive, bgLoop]);
    await frame();
    check(dialog()!.textContent?.includes("curl https://example.com"), "popover drifted when a new request arrived");
    check(!dialog()!.textContent?.includes("sudo reboot"), "prepended request hijacked active review card");
    check(dialog()!.textContent?.includes("2 / 5"), "pager did not update locked item index");

    // Step to destructive item -> high-risk hint shown, no session-always grant.
    const nextBtn = () => dialog()!.querySelector<HTMLButtonElement>(`button[aria-label="${t("approval.quickReviewNext")}"]`);
    const prevBtn = () => dialog()!.querySelector<HTMLButtonElement>(`button[aria-label="${t("approval.quickReviewPrev")}"]`);
    check(nextBtn(), "next pager button missing");
    nextBtn()!.click();
    await frame();
    check(dialog()!.textContent?.includes("rm -rf build"), "did not advance to destructive request");
    check(dialog()!.textContent?.includes(t("approval.quickReviewHighRiskHint")), "missing high-risk context warning");

    nextBtn()!.click();
    await frame();
    check(dialog()!.textContent?.includes(t("approval.doomLoopBadge")), "did not advance to the repeat guard");
    check(dialog()!.textContent?.includes(t("approval.doomLoopMcpAllServers")), "embedded repeat card missing MCP scope");
    check(!dialog()!.textContent?.includes(t("approval.quickReviewHighRiskHint")), "quick review mislabeled the repeat guard as destructive");

    // Step to question item -> preview + Go Answer button only, never Allow Once.
    nextBtn()!.click();
    await frame();
    check(dialog()!.textContent?.includes("Pick deploy strategy?"), "question prompt missing");
    check(buttonLabels(dialog()!).some((l) => l.includes(t("approval.quickReviewGoAnswer"))), "go-to-session answer button missing");
    check(!buttonLabels(dialog()!).some((l) => l.includes(t("approval.allowOnce"))), "question item must never show Allow Once");

    // Step back to the safe command and approve in-place without switching active session.
    for (let i = 0; i < 3; i++) {
      prevBtn()!.click();
      await frame();
    }
    check(dialog()!.textContent?.includes("curl https://example.com"), "did not navigate back to safe request");
    const allowBtn = Array.from(dialog()!.querySelectorAll("button")).find((b) =>
      (b.textContent ?? "").includes(t("approval.allowOnce"))
    );
    check(allowBtn, "Allow Once button missing on safe request");
    allowBtn!.click();
    await frame();
    await frame();
    check(repliedCalls.length === 1 && repliedCalls[0].id === "per_rnr_bg_safe" && repliedCalls[0].dir === "/repo-bg", "reply did not target background session directory");
    check(workspace.activeSessionID === "ses_current", "in-place approval unexpectedly switched active session");

    // Clearing remaining requests auto-closes the popover.
    setWorkspace("pendingPermissions", []);
    setWorkspace("pendingQuestions", []);
    await frame();
    check(!isQuickApprovalPopoverOpen(), "popover target state did not clear after last request resolved");
    check(!dialog() || dialog()!.dataset.state === "exit", "popover did not enter exit state after last request resolved");
    await new Promise((resolve) => setTimeout(resolve, 220));
    check(!dialog(), "popover did not unmount after exit transition");
    results.push("quick approval popover reviews in place without drift or session switch");
  } finally {
    closeQuickApprovalPopover();
    disposePopover();
    host.remove();
    anchor.remove();
    hoxiAPI.replyPermission = origReplyPermission;
    hoxiAPI.listApprovalAudit = origListAudit;
    deleteCachedProjectSessions("/repo-bg");
    setWorkspace("pendingPermissions", []);
    setWorkspace("pendingQuestions", []);
  }
  // ApprovalDockStack paginates multiple concurrent approvals without vertical stacking
  const stackHost = document.createElement("div");
  document.body.appendChild(stackHost);
  const stackReqs: PermissionRequest[] = [
    request("per_rnr_stack_1", "echo first"),
    request("per_rnr_stack_2", "echo second"),
  ];
  const disposeStack = render(() => <ApprovalDockStack requests={stackReqs} />, stackHost);
  try {
    await frame();
    check(stackHost.textContent?.includes("1 / 2"), "dock stack missing 1 / 2 pager");
    check(stackHost.textContent?.includes("echo first") && !stackHost.textContent?.includes("echo second"), "dock stack should only render active card");
    const nextBtn = stackHost.querySelector<HTMLButtonElement>(`button[aria-label="${t("approval.quickReviewNext")}"]`);
    check(nextBtn, "dock stack next button missing");
    nextBtn!.click();
    await frame();
    check(stackHost.textContent?.includes("2 / 2") && stackHost.textContent?.includes("echo second"), "dock stack did not paginate to second card");
    results.push("ApprovalDockStack paginates concurrent pending approvals");
  } finally {
    disposeStack();
    stackHost.remove();
  }

  return results;
}
