// web/src/__tests__/convoy-scope-recovery.browser.tsx
// Browser DOM tests verifying preflight detection, autoStart pause, one-click
// "Add to workspace & start", non-addable security rejections, and ConvoyModal
// parity when convoy subtasks target directories outside the active workspace.
import { render } from "solid-js/web";
import ConvoyModal from "../components/orchestration/ConvoyModal";
import MarkdownBlocks from "../components/timeline/MarkdownBlocks";
import { parseMarkdownBlocks } from "../components/timeline/markdown-parser";
import { t } from "../i18n";
import {
  autoStartLiveTurnConvoyPlans,
  clearBoundInlineConvoyPlan,
  clearSessionLiveStreamedMessages,
  computeSubtaskPlanCardKey,
  markLiveStreamedAssistantMessage,
  parseSubtaskPlanBlock,
  setWorkspace,
} from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";

function setInputValue(el: HTMLInputElement | HTMLTextAreaElement, value: string): void {
  el.value = value;
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

async function flush(ticks = 6): Promise<void> {
  for (let i = 0; i < ticks; i++) {
    await new Promise<void>((resolve) => setTimeout(resolve, 15));
  }
}

export async function runBrowserTest(): Promise<string[]> {
  const sessionID = "ses_convoy_scope_recovery";
  const primaryDir = "/Users/dev/code/hoxi";
  const externalRepo = "/Users/dev/code/billing";
  const externalRepoSub = "/Users/dev/code/billing/internal/auth";
  const forbiddenPath = "/Users/dev/.ssh";
  const originalFetch = window.fetch;

  let workspaceFolders = [
    { id: "fld_primary", path: primaryDir, isPrimary: true, position: 0 },
  ];
  const createdRequests: Array<Record<string, unknown>> = [];
  let workspacePutCalls = 0;
  let planSeq = 0;

  const isFolderConfigured = (rawDir: string) =>
    workspaceFolders.some(
      (f) => rawDir === f.path || rawDir.startsWith(`${f.path}/`)
    );

  window.fetch = async (input, init) => {
    const url =
      typeof input === "string"
        ? input
        : input instanceof URL
          ? input.toString()
          : input.url;
    const method = (init?.method || "GET").toUpperCase();

    if (url.includes("/api/hoxi/workspaces/ws_recovery") && method === "PUT") {
      workspacePutCalls++;
      const body = JSON.parse(String(init?.body || "{}")) as {
        name?: string;
        color?: string;
        folders?: Array<{ path: string; isPrimary?: boolean }>;
      };
      workspaceFolders = (body.folders || []).map((f, idx) => ({
        id: `fld_${idx}`,
        path: f.path,
        isPrimary: Boolean(f.isPrimary),
        position: idx,
      }));
      return Response.json({
        id: "ws_recovery",
        name: body.name || "Hoxi",
        color: body.color || "#5EA0F7",
        folders: workspaceFolders,
      });
    }

    if (url.includes("/api/hoxi/orchestration/normalize-scope") && method === "POST") {
      const body = JSON.parse(String(init?.body || "{}")) as {
        tasks?: Array<{ id?: string; directory?: string; targetPaths?: string[] }>;
      };
      const tasks = (body.tasks || []).map((task) => {
        const dir = (task.directory || "").trim();
        if (!dir || isFolderConfigured(dir)) {
          return { valid: true, directory: dir };
        }
        if (dir === forbiddenPath) {
          return {
            valid: false,
            directory: dir,
            errorCode: "forbidden_path",
            errorPath: dir,
          };
        }
        if (dir === externalRepo || dir.startsWith(`${externalRepo}/`)) {
          return {
            valid: false,
            directory: dir,
            errorCode: "outside_workspace",
            errorPath: dir,
            suggestedRoot: externalRepo,
          };
        }
        return {
          valid: false,
          directory: dir,
          errorCode: "path_not_found",
          errorPath: dir,
        };
      });
      return Response.json({ directory: primaryDir, tasks });
    }

    if (url.includes("/api/hoxi/orchestration/plans") && method === "POST") {
      const body = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
      const reqTasks = Array.isArray(body.tasks)
        ? (body.tasks as Array<Record<string, unknown>>)
        : [];
      for (const task of reqTasks) {
        const dir = String(task.directory || "").trim();
        if (dir && !isFolderConfigured(dir)) {
          return new Response(
            JSON.stringify({
              error: `task "${String(task.id || "")}" targets "${dir}", which is not in the current workspace`,
              code: dir === forbiddenPath ? "forbidden_path" : "outside_workspace",
              taskID: String(task.id || ""),
              path: dir,
              ...(dir === forbiddenPath ? {} : { suggestedRoot: externalRepo }),
              issues: [
                {
                  code: dir === forbiddenPath ? "forbidden_path" : "outside_workspace",
                  taskID: String(task.id || ""),
                  path: dir,
                  ...(dir === forbiddenPath ? {} : { suggestedRoot: externalRepo }),
                },
              ],
            }),
            { status: 400, headers: { "Content-Type": "application/json" } }
          );
        }
      }
      createdRequests.push(body);
      planSeq++;
      return Response.json({
        id: `plan_recovery_${planSeq}`,
        parentSessionID: sessionID,
        title: String(body.title || "Convoy"),
        directory: primaryDir,
        concurrency: Number(body.concurrency || 1),
        isolated: true,
        status: "succeeded",
        finalizeStatus: "skipped",
        createdAt: 1000,
        updatedAt: 2000,
        tasks: reqTasks.map((item) => ({ ...item, status: "succeeded" })),
      });
    }

    return Response.json([]);
  };

  setWorkspace({
    activeSessionID: sessionID,
    activeProjectID: "ws_recovery",
    rootDir: primaryDir,
    savedWorkspaces: [
      {
        id: "ws_recovery",
        name: "Hoxi",
        color: "#5EA0F7",
        folders: workspaceFolders,
        createdAt: "2026-01-01T00:00:00Z",
        updatedAt: "2026-01-01T00:00:00Z",
      },
    ],
    sessions: [
      {
        id: sessionID,
        title: "Main",
        directory: primaryDir,
        projectID: "ws_recovery",
        time: { created: 1, updated: 1 },
      },
    ],
  });

  const host = document.createElement("div");
  document.body.append(host);
  const cleanupKeys: string[] = [];

  try {
    // 1. Live turn with autoStart:true targeting an external directory pauses autoStart
    //    instead of firing a failing 400 request immediately.
    const autoOutsideBlock = JSON.stringify({
      title: "Billing Security Hardening",
      autoStart: true,
      concurrency: 1,
      tasks: [
        {
          id: "billing-core-security-hardening",
          title: "Billing host hardening",
          directory: externalRepoSub,
          prompt: "Audit and harden billing auth and SSRF",
        },
      ],
    });
    const autoOutsideKey = computeSubtaskPlanCardKey(
      parseSubtaskPlanBlock(autoOutsideBlock)!,
      sessionID,
      "msg_out:prt_out:b0"
    );
    cleanupKeys.push(autoOutsideKey);
    clearBoundInlineConvoyPlan(autoOutsideKey);
    clearSessionLiveStreamedMessages(sessionID);
    setWorkspace("messagesBySession", sessionID, [
      {
        info: {
          id: "msg_out",
          sessionID,
          role: "assistant",
          finish: "stop",
          time: { created: 10, completed: 20 },
        },
        parts: [
          {
            id: "prt_out",
            sessionID,
            messageID: "msg_out",
            type: "text",
            text: "```hoxi-subtasks\n" + autoOutsideBlock + "\n```",
          },
        ],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionID, "msg_out");
    setWorkspace("statusBySession", sessionID, { type: "idle" });

    autoStartLiveTurnConvoyPlans(sessionID);
    await flush();
    assertEqual(
      createdRequests.length,
      0,
      "autoStart must pause when a task targets a folder outside the active workspace"
    );

    // 2. InlineSubtaskPlanCard highlights external badge, renders localized preflight banner,
    //    and clicking "Add to workspace & start" adds the suggested Git root then launches.
    let dispose = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + autoOutsideBlock + "\n```")}
          blockScopeKey="msg_out:prt_out"
        />
      ),
      host
    );
    try {
      await flush(8);
      const banner = host.querySelector('[data-convoy-scope-banner="outside_workspace"]');
      assertTrue(Boolean(banner), "preflight renders outside_workspace guidance banner");
      assertTrue(
        Boolean(host.querySelector('[data-convoy-scope-external="true"]')),
        "task row highlights external directory pill"
      );
      assertTrue(
        !host.textContent?.includes("is outside plan directory"),
        "raw English backend error is never shown"
      );

      const addAndStartBtn = host.querySelector<HTMLButtonElement>("[data-convoy-scope-add-start]")!;
      assertTrue(Boolean(addAndStartBtn), "Add to workspace & start button is shown");
      addAndStartBtn.click();
      await flush(10);

      assertEqual(workspacePutCalls, 1, "clicking button saves updated workspace folders once");
      assertTrue(
        workspaceFolders.some((f) => f.path === externalRepo),
        "enclosing Git repository root was added to workspace"
      );
      assertEqual(createdRequests.length, 1, "plan launched automatically after adding folder");
    } finally {
      dispose();
      host.innerHTML = "";
    }

    // 3. Forbidden path (~/.ssh) NEVER displays an Add button, and "Edit directory" opens editing and focuses the input.
    const forbiddenBlock = JSON.stringify({
      title: "Forbidden Plan",
      autoStart: false,
      concurrency: 1,
      tasks: [
        {
          id: "ssh-task",
          title: "Touch ssh",
          directory: forbiddenPath,
          prompt: "Inspect ssh config",
        },
      ],
    });
    const forbiddenKey = computeSubtaskPlanCardKey(
      parseSubtaskPlanBlock(forbiddenBlock)!,
      sessionID,
      "msg_forb:prt_forb:b0"
    );
    cleanupKeys.push(forbiddenKey);
    clearBoundInlineConvoyPlan(forbiddenKey);

    dispose = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + forbiddenBlock + "\n```")}
          blockScopeKey="msg_forb:prt_forb"
        />
      ),
      host
    );
    try {
      await flush(8);
      assertTrue(
        Boolean(host.querySelector('[data-convoy-scope-banner="forbidden_path"]')),
        "forbidden path renders forbidden_path banner"
      );
      assertEqual(
        host.querySelector("[data-convoy-scope-add-start]"),
        null,
        "forbidden path must never offer Add to workspace & start"
      );
      assertEqual(
        host.querySelector("[data-convoy-scope-add-only]"),
        null,
        "forbidden path must never offer Add external folder"
      );

      const editDirBtn = host.querySelector<HTMLButtonElement>("[data-convoy-scope-edit-dir]")!;
      assertTrue(Boolean(editDirBtn), "Edit directory button is available");
      editDirBtn.click();
      await flush(4);

      const dirInput = host.querySelector<HTMLInputElement>(
        'input[data-convoy-field="directory"][data-convoy-task-index="0"]'
      );
      assertTrue(Boolean(dirInput), "clicking Edit directory enters edit mode");
      assertEqual(document.activeElement, dirInput, "Edit directory focuses the task directory input");
    } finally {
      dispose();
      host.innerHTML = "";
    }

    // 4. ConvoyModal shares the exact same banner & recovery flow when reset to primary-only workspace.
    workspaceFolders = [{ id: "fld_primary", path: primaryDir, isPrimary: true, position: 0 }];
    setWorkspace("savedWorkspaces", [
      {
        id: "ws_recovery",
        name: "Hoxi",
        color: "#5EA0F7",
        folders: workspaceFolders,
        createdAt: "2026-01-01T00:00:00Z",
        updatedAt: "2026-01-01T00:00:00Z",
      },
    ]);
    const beforeModalPut = workspacePutCalls;
    const beforeModalCreate = createdRequests.length;

    dispose = render(
      () => <ConvoyModal open={true} directory={primaryDir} onClose={() => {}} />,
      host
    );
    try {
      await flush(4);
      const dirInput = host.querySelector<HTMLInputElement>('input[data-convoy-field="directory"]')!;
      const promptInput = host.querySelector<HTMLTextAreaElement>(
        `textarea[placeholder="${t("timeline.convoyTaskPlaceholder")}"]`
      )!;
      setInputValue(dirInput, externalRepo);
      setInputValue(promptInput, "Audit billing from modal");

      // Wait for the 180ms edit-mode preflight debounce + response.
      await new Promise<void>((resolve) => setTimeout(resolve, 260));
      await flush(6);

      assertTrue(
        Boolean(host.querySelector('[data-convoy-scope-banner="outside_workspace"]')),
        "ConvoyModal renders outside_workspace banner"
      );
      const modalAddStart = host.querySelector<HTMLButtonElement>("[data-convoy-scope-add-start]")!;
      assertTrue(Boolean(modalAddStart), "ConvoyModal renders Add to workspace & start");
      modalAddStart.click();
      await flush(10);

      assertEqual(workspacePutCalls, beforeModalPut + 1, "ConvoyModal adds folder to workspace");
      assertEqual(createdRequests.length, beforeModalCreate + 1, "ConvoyModal launches after adding folder");
    } finally {
      dispose();
      host.innerHTML = "";
    }

    return [
      "Convoy external-directory preflight, autoStart pause, one-click add-and-start, forbidden-path guard, and ConvoyModal parity verified",
    ];
  } finally {
    window.fetch = originalFetch;
    host.remove();
    for (const key of cleanupKeys) clearBoundInlineConvoyPlan(key);
    clearSessionLiveStreamedMessages(sessionID);
  }
}
