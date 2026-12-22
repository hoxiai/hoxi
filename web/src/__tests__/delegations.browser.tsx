import { render } from "solid-js/web";
import { DelegationSessionBanner } from "../components/delegation/DelegationSessionBanner";
import DelegationModal from "../components/delegation/DelegationModal";
import Composer from "../components/timeline/Composer";
import { t } from "../i18n";
import { hoxiAPI } from "../services/api";
import { setSurfaceMode } from "../store/layout";
import {
  bringDelegationResultBack, formatDelegationResultForComposer, handleDelegationUpdatedEvent,
  openDelegationModal, resetDelegationStoreForTests, setWorkspace,
  type CreateDelegationRequest, type DelegationItem,
} from "../store/workspace";
import { assertEqual } from "./test-harness";

const tick = () => new Promise<void>((resolve) => setTimeout(resolve, 0));
const sid = "ses_source";
const item: DelegationItem = {
  id: "del_test", sourceSessionID: sid, sourceDirectory: "/repo/a", sourceProjectID: "a",
  targetSessionID: "ses_target", targetDirectory: "/repo/c", targetProjectID: "c",
  title: "Task", prompt: "Request", resultSummary: "RESULT", status: "completed",
  createdAt: 1, updatedAt: 2,
};

function profiles() {
  return ["a", "b", "c"].map((id) => ({
    id, name: id, color: "#abcdef", createdAt: "", updatedAt: "",
    folders: [{ id: "fld_" + id, path: "/repo/" + id, isPrimary: true, position: 0 }],
  }));
}

function typeInto(el: HTMLTextAreaElement | HTMLInputElement, value: string) {
  el.value = value;
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

export async function runBrowserTest(): Promise<string[]> {
  const root = document.createElement("div");
  document.body.append(root);
  const originalFetch = window.fetch;
  const originalList = hoxiAPI.listWorkspaces;
  const created: CreateDelegationRequest[] = [];
  let releaseList!: () => void;
  const listReady = new Promise<void>((resolve) => { releaseList = resolve; });
  let reads = 0, lists = 0, marks = 0;
  let dispose: (() => void) | undefined;
  const results: string[] = [];
  try {
    setSurfaceMode("code");
    setWorkspace({
      activeSessionID: sid, activeProjectID: "a", rootDir: "/repo/a", connected: true,
      bootstrappingSessions: false, savedWorkspaces: profiles(),
      sessions: [sid, "ses_other"].map((id) => ({
        id, projectID: "a", directory: "/repo/a", title: id, time: { created: 1, updated: 1 },
      })),
    });
    window.fetch = async (input, init) => {
      const url = String(input);
      if (url.includes("mark-sent-back")) {
        marks++;
        return Response.json({ ...item, sentBackAt: 42 });
      }
      if (url.includes("/delegations?")) {
        if (++reads > 3) await tick(); // Allow assertions to run even if a request loop regresses.
        return Response.json({ sessionID: sid, incoming: null, outgoing: [] });
      }
      if (url.endsWith("/delegations") && init?.method === "POST") {
        created.push(JSON.parse(String(init.body)));
        return Response.json(item);
      }
      return Response.json([]);
    };
    hoxiAPI.listWorkspaces = async () => {
      if (++lists > 1) await tick();
      await listReady;
      return { workspaces: profiles() };
    };

    dispose = render(() => <DelegationSessionBanner />, root);
    await tick();
    assertEqual(reads, 1, "empty responses must not trigger another GET");
    handleDelegationUpdatedEvent({ sourceSessionID: sid });
    await tick();
    assertEqual(reads, 2, "one refresh per update event");
    dispose();
    results.push("Delegation banner loads once and still refreshes on an update");

    openDelegationModal({ sourceSessionID: sid, initialPrompt: "initial", targetProjectID: "b" });
    dispose = render(() => <DelegationModal />, root);
    const prompt = root.querySelector<HTMLTextAreaElement>("[data-delegation-prompt]")!;
    typeInto(prompt, "user edit");
    typeInto(root.querySelector<HTMLInputElement>("[data-delegation-title]")!, "edited title");
    root.querySelector<HTMLButtonElement>('[data-delegation-target="c"]')!.click();
    Array.from(root.querySelectorAll("button")).find((el) => el.textContent?.trim() === t("delegation.sandboxLocal"))!.click();
    releaseList();
    await tick();
    assertEqual(lists, 1, "one workspace refresh per opening");
    assertEqual(prompt.value, "user edit");
    root.querySelector<HTMLButtonElement>("[data-delegation-submit]")!.click();
    await tick();
    assertEqual(created.length, 1);
    assertEqual(created[0].prompt, "user edit");
    assertEqual(created[0].title, "edited title");
    assertEqual(created[0].targetProjectID, "c");
    assertEqual(created[0].sandboxMode, "local");
    dispose();
    results.push("Workspace refresh preserves edited delegation and selected target");

    dispose = render(() => <Composer />, root);
    const draft = root.querySelector("textarea")!;
    typeInto(draft, "unsent draft");
    await bringDelegationResultBack(item);
    const first = "unsent draft\n\n" + formatDelegationResultForComposer(item);
    assertEqual(draft.value, first, "append to current draft");
    assertEqual(marks, 1);
    dispose();

    const pending = bringDelegationResultBack(item, "second");
    await tick();
    assertEqual(marks, 1, "no receipt before composer mounts");
    setWorkspace("activeSessionID", "ses_other");
    dispose = render(() => <Composer />, root);
    const restored = root.querySelector("textarea")!;
    assertEqual(restored.value, "", "never deliver to a different session");
    setWorkspace("bootstrappingSessions", true);
    setWorkspace("activeSessionID", sid);
    await tick();
    assertEqual(marks, 1);
    assertEqual(restored.value, first, "original draft restored before delivery");
    setWorkspace("bootstrappingSessions", false);
    await pending;
    assertEqual(restored.value, first + "\n\n" + formatDelegationResultForComposer(item, "second"));
    assertEqual(marks, 2);
    results.push("Only the mounted source composer appends results and acknowledges delivery");
    return results;
  } finally {
    dispose?.();
    resetDelegationStoreForTests();
    window.fetch = originalFetch;
    hoxiAPI.listWorkspaces = originalList;
    root.remove();
  }
}
