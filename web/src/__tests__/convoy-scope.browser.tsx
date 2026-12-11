import { render } from "solid-js/web";
import ConvoyModal from "../components/orchestration/ConvoyModal";
import MarkdownBlocks from "../components/timeline/MarkdownBlocks";
import { parseMarkdownBlocks } from "../components/timeline/markdown-parser";
import { t } from "../i18n";
import {
  clearBoundInlineConvoyPlan,
  computeSubtaskPlanCardKey,
  parseSubtaskPlanBlock,
  setWorkspace,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, assertTrue } from "./test-harness";

function setInputValue(el: HTMLInputElement | HTMLTextAreaElement, value: string): void {
  el.value = value;
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

async function flush(ticks = 4): Promise<void> {
  for (let i = 0; i < ticks; i++) {
    await new Promise<void>((resolve) => setTimeout(resolve, 10));
  }
}

export async function runBrowserTest(): Promise<string[]> {
  const sessionID = "ses_convoy_scope_browser";
  const directory = "/repo-convoy-browser";
  const originalFetch = window.fetch;
  const createdRequests: Array<Record<string, unknown>> = [];
  let planCounter = 0;

  window.fetch = async (input, init) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    if (url.includes("/api/hoxi/orchestration/draft")) {
      return Response.json({
        title: "Editor update",
        concurrency: 2,
        model: "test-model",
        tasks: [
          {
            id: "task-1",
            title: "Edit nested repo",
            prompt: "Edit modules/team/apps/editor/entry.txt",
            directory: "modules/team/apps/editor",
            targetPaths: ["modules/team/apps/editor/entry.txt"],
          },
        ],
      });
    }
    if (url.includes("/api/hoxi/orchestration/plans") && init?.method === "POST") {
      const body = JSON.parse(String(init.body || "{}")) as Record<string, unknown>;
      createdRequests.push(body);
      planCounter++;
      const reqTasks = Array.isArray(body.tasks) ? body.tasks : [];
      return Response.json({
        id: `plan_browser_${planCounter}`,
        parentSessionID: body.parentSessionID || sessionID,
        title: String(body.title || "Convoy"),
        directory,
        concurrency: Number(body.concurrency || 1),
        isolated: true,
        status: "succeeded",
        finalizeStatus: "skipped",
        createdAt: 1000,
        updatedAt: 2000,
        tasks: reqTasks.map((item: Record<string, unknown>) => ({
          ...item,
          status: "succeeded",
        })),
      });
    }
    if (url.includes("/api/hoxi/orchestration/plans/")) {
      const id = url.split("/api/hoxi/orchestration/plans/")[1].split("?")[0];
      return Response.json({
        id,
        parentSessionID: sessionID,
        title: "Bound Plan",
        directory,
        concurrency: 1,
        isolated: true,
        status: "succeeded",
        finalizeStatus: "skipped",
        createdAt: 1000,
        updatedAt: 2000,
        tasks: [{ id: "task-1", prompt: "done", status: "succeeded" }],
      });
    }
    return Response.json([]);
  };

  setWorkspace({
    activeSessionID: sessionID,
    rootDir: directory,
    sessions: [{ id: sessionID, title: "Main", directory, time: { created: 1, updated: 1 } }],
  });

  const host = document.createElement("div");
  document.body.append(host);
  const cleanupKeys: string[] = [];

  try {
    // 1. ConvoyModal: draft exposes directory/targetPaths and editing them submits only updated scope.
    let disposeModal = render(
      () => <ConvoyModal open={true} directory={directory} onClose={() => {}} />,
      host
    );
    try {
      await flush();
      const goalInput = host.querySelector<HTMLTextAreaElement>(
        `textarea[placeholder="${t("timeline.convoyDraftPlaceholder")}"]`
      )!;
      assertTrue(Boolean(goalInput), "ConvoyModal renders goal textarea");
      setInputValue(goalInput, "Update editor entry");
      const draftBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(t("timeline.convoyDraftGenerate"))
      )!;
      draftBtn.click();
      await flush();

      const dirInput = host.querySelector<HTMLInputElement>('input[data-convoy-field="directory"]')!;
      const targetInput = host.querySelector<HTMLInputElement>('input[data-convoy-field="targetPaths"]')!;
      const promptInput = host.querySelector<HTMLTextAreaElement>(
        `textarea[placeholder="${t("timeline.convoyTaskPlaceholder")}"]`
      )!;
      assertEqual(dirInput.value, "modules/team/apps/editor", "draft directory is visible in editor");
      assertEqual(
        targetInput.value,
        "modules/team/apps/editor/entry.txt",
        "draft targetPaths are visible in editor"
      );

      // Change task from nested repo to root README.md by clearing directory and updating targetPaths.
      setInputValue(dirInput, "");
      setInputValue(targetInput, "README.md");
      setInputValue(promptInput, "Update root README.md");

      const startBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(t("timeline.convoyStart"))
      )!;
      startBtn.click();
      await flush();

      assertEqual(createdRequests.length, 1, "ConvoyModal submits one plan");
      const submittedTasks = createdRequests[0].tasks as Array<Record<string, unknown>>;
      assertEqual(submittedTasks[0].directory, undefined, "cleared draft directory must not be submitted");
      assertDeepEqual(
        submittedTasks[0].targetPaths,
        ["README.md"],
        "updated targetPaths replace stale nested paths"
      );
    } finally {
      disposeModal();
      host.innerHTML = "";
    }

    // 2. Two inline subtask cards in the same session with different targetPaths stay isolated.
    const clientBlock = JSON.stringify({
      title: "Docs update",
      concurrency: 1,
      tasks: [{ id: "task-1", prompt: "Update README", targetPaths: ["client/README.md"] }],
    });
    const serverBlock = JSON.stringify({
      title: "Docs update",
      concurrency: 1,
      tasks: [{ id: "task-1", prompt: "Update README", targetPaths: ["server/README.md"] }],
    });
    const parsedClient = parseSubtaskPlanBlock(clientBlock)!;
    const parsedServer = parseSubtaskPlanBlock(serverBlock)!;
    cleanupKeys.push(
      computeSubtaskPlanCardKey(parsedClient, sessionID, "msg_1:prt_1:b0"),
      computeSubtaskPlanCardKey(parsedServer, sessionID, "msg_2:prt_2:b0"),
      computeSubtaskPlanCardKey(parsedClient, sessionID, "msg_3:prt_3:b0")
    );
    for (const key of cleanupKeys) clearBoundInlineConvoyPlan(key);

    const disposeCards = render(
      () => (
        <div>
          <div data-card="client">
            <MarkdownBlocks
              blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + clientBlock + "\n```")}
              blockScopeKey="msg_1:prt_1"
            />
          </div>
          <div data-card="server">
            <MarkdownBlocks
              blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + serverBlock + "\n```")}
              blockScopeKey="msg_2:prt_2"
            />
          </div>
          <div data-card="client-dup">
            <MarkdownBlocks
              blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + clientBlock + "\n```")}
              blockScopeKey="msg_3:prt_3"
            />
          </div>
        </div>
      ),
      host
    );
    try {
      await flush();
      const clientCard = host.querySelector('[data-card="client"]')!;
      const serverCard = host.querySelector('[data-card="server"]')!;
      const dupCard = host.querySelector('[data-card="client-dup"]')!;
      assertTrue(
        clientCard.textContent?.includes("client/README.md"),
        "client card surfaces targetPaths"
      );
      assertTrue(
        serverCard.textContent?.includes("server/README.md"),
        "server card surfaces targetPaths"
      );

      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      const startClientBtn = Array.from(clientCard.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(startLabel)
      )!;
      startClientBtn.click();
      await flush();

      // Client card transitioned to live/completed view; server card and duplicate message card stay unstarted.
      assertEqual(
        Array.from(clientCard.querySelectorAll("button")).some((btn) =>
          btn.textContent?.includes(startLabel)
        ),
        false,
        "started client card transitions out of draft mode"
      );
      assertTrue(
        Array.from(serverCard.querySelectorAll("button")).some((btn) =>
          btn.textContent?.includes(startLabel)
        ),
        "server card remains unstarted and does not bind client card's plan"
      );
      assertTrue(
        Array.from(dupCard.querySelectorAll("button")).some((btn) =>
          btn.textContent?.includes(startLabel)
        ),
        "duplicate card in another message remains unstarted and does not bind first card's plan"
      );
    } finally {
      disposeCards();
    }

    return [
      "ConvoyModal exposes and submits edited/cleared directory & targetPaths, and inline subtask plan cards bind independently across distinct targets and message blocks",
    ];
  } finally {
    for (const key of cleanupKeys) clearBoundInlineConvoyPlan(key);
    host.remove();
    window.fetch = originalFetch;
  }
}
