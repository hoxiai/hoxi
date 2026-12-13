// web/src/store/intake-portal.ts
import { createMemo, createSignal } from "solid-js";
import { errorMessageOf } from "../services/http";
import {
  extractPortalRouteToken,
  intakeAPI,
  requireIntakeAPI,
  type IntakeAttachmentRef,
  type IntakeTaskItem,
  type SanitizedExecutionTimeline,
} from "../services/intake-api";

const initialRouteToken = extractPortalRouteToken();

const [portalToken, setPortalToken] = createSignal<string | null>(initialRouteToken);
const [portalProjectName, setPortalProjectName] = createSignal("");
const [portalTesterLabel, setPortalTesterLabel] = createSignal("");
const [portalTasks, setPortalTasks] = createSignal<IntakeTaskItem[]>([]);
const [activePortalTaskID, setActivePortalTaskID] = createSignal<string | null>(null);
const [portalTimeline, setPortalTimeline] = createSignal<SanitizedExecutionTimeline | null>(null);
const [portalLoading, setPortalLoading] = createSignal(false);
const [portalAuthFailed, setPortalAuthFailed] = createSignal(false);
const [portalConnected, setPortalConnected] = createSignal(false);
const [portalError, setPortalError] = createSignal<string | null>(null);

let portalInfoSeq = 0;
let portalTimelineSeq = 0;
let portalSnapshotEpoch = 0;
let portalGeneration = 0;
let releasePortal: (() => void) | undefined;

function clearPortalSnapshot(): void {
  portalSnapshotEpoch++;
  portalInfoSeq++;
  portalTimelineSeq++;
  setActivePortalTaskID(null);
  setPortalTasks([]);
  setPortalTimeline(null);
  setPortalTesterLabel("");
  setPortalProjectName("");
}

export function stopTesterPortal(): void {
  portalGeneration++;
  releasePortal?.();
  releasePortal = undefined;
  clearPortalSnapshot();
  setPortalConnected(false);
  setPortalLoading(false);
  setPortalError(null);
  setPortalToken(initialRouteToken);
}

function revokeTesterPortal(): void {
  stopTesterPortal();
  setPortalAuthFailed(true);
}

export {
  activePortalTaskID,
  portalAuthFailed,
  portalConnected,
  portalError,
  portalLoading,
  portalProjectName,
  portalTasks,
  portalTesterLabel,
  portalTimeline,
  portalToken,
  setPortalError,
};

export function isTesterPortalMode(): boolean {
  return Boolean(portalToken());
}

const externalPortalDetectors: Array<() => boolean> = [];

export function registerExternalPortalDetector(fn: () => boolean): void {
  if (!externalPortalDetectors.includes(fn)) {
    externalPortalDetectors.push(fn);
  }
}

export function isExternalPortalMode(): boolean {
  return externalPortalDetectors.some((fn) => fn());
}

export function isAnyPortalMode(): boolean {
  return isTesterPortalMode() || isExternalPortalMode();
}

export const activePortalTask = createMemo(() => {
  const id = activePortalTaskID();
  if (!id) return null;
  return portalTasks().find((t) => t.id === id) ?? null;
});

// Any endpoint can be the first to observe a revoked grant. A late 401 from
// an earlier mount must not tear down the next portal or its event stream.
async function portalRequest<T>(request: Promise<T>): Promise<T> {
  const generation = portalGeneration;
  try {
    return await request;
  } catch (err) {
    if (generation === portalGeneration && (err as { status?: number } | null)?.status === 401) {
      revokeTesterPortal();
    }
    throw err;
  }
}

export async function refreshPortalInfo(): Promise<void> {
  const tok = portalToken();
  if (!tok || !intakeAPI || portalAuthFailed()) return;
  const seq = ++portalInfoSeq;
  try {
    const info = await portalRequest(intakeAPI.getPortalInfo(tok));
    if (seq !== portalInfoSeq) return;
    setPortalProjectName(info.projectName || "");
    setPortalTesterLabel(info.label || "");
    setPortalTasks(info.tasks || []);
    setPortalAuthFailed(false);
  } catch (err) {
    if (seq !== portalInfoSeq) return;
    // A relay with no route for this token returns 503 for both a revoked
    // link and an offline desktop. Hide stale data but allow reconnection.
    if (!portalConnected() || (err as { status?: number } | null)?.status === 503) clearPortalSnapshot();
    setPortalError(errorMessageOf(err, "Failed to load portal tasks"));
  }
}

export async function refreshActivePortalTimeline(targetTaskID?: string | null): Promise<void> {
  const tok = portalToken();
  const tid = targetTaskID !== undefined ? targetTaskID : activePortalTaskID();
  if (!tok || !tid || !intakeAPI || portalAuthFailed()) {
    portalTimelineSeq++;
    setPortalTimeline(null);
    return;
  }
  const seq = ++portalTimelineSeq;
  try {
    const tl = await portalRequest(intakeAPI.getPortalTimeline(tok, tid));
    if (seq === portalTimelineSeq && activePortalTaskID() === tid) {
      setPortalTimeline(tl);
    }
  } catch {
    // Keep existing snapshot on transient error
  }
}

export function selectPortalTask(taskID: string | null): void {
  setActivePortalTaskID(taskID);
  setPortalError(null);
  if (!taskID) {
    portalTimelineSeq++;
    setPortalTimeline(null);
    return;
  }
  void refreshActivePortalTimeline(taskID);
}

export function mountTesterPortal(explicitToken?: string): () => void {
  stopTesterPortal();
  const tok = (explicitToken ?? initialRouteToken ?? "").trim();
  if (!tok || !intakeAPI) {
    setPortalAuthFailed(true);
    return () => {};
  }
  const generation = portalGeneration;
  setPortalAuthFailed(false);
  setPortalToken(tok);
  setPortalLoading(true);
  void refreshPortalInfo()
    .then(() => {
      if (generation !== portalGeneration) return;
      const list = portalTasks();
      if (list.length > 0 && !activePortalTaskID()) {
        selectPortalTask(list[0].id);
      }
    })
    .finally(() => {
      if (generation === portalGeneration) setPortalLoading(false);
    });

  let needsResync = false;
  const disconnect = intakeAPI.connectPortalStream(tok, {
    onConnectionChange: (ok) => {
      if (generation !== portalGeneration) return;
      setPortalConnected(ok);
      // EventSource hides HTTP status. Revalidate after a dropped stream so
      // revoked credentials cannot trigger endless reconnects or stale views.
      if (!ok) {
        needsResync = true;
        void refreshPortalInfo();
      }
    },
    onEvent: (evt) => {
      if (generation !== portalGeneration) return;
      if (evt.type === "revoked") {
        revokeTesterPortal();
      } else if (evt.type === "connected") {
        if (needsResync) {
          setPortalError(null);
          void refreshPortalInfo();
          if (activePortalTaskID()) {
            void refreshActivePortalTimeline(activePortalTaskID());
          }
        }
        needsResync = true;
      } else if (evt.type === "task.updated") {
        void refreshPortalInfo();
        if (evt.taskId && evt.taskId === activePortalTaskID()) {
          void refreshActivePortalTimeline(evt.taskId);
        }
      } else if (evt.type === "timeline.updated") {
        if (!evt.taskId || evt.taskId === activePortalTaskID()) {
          void refreshActivePortalTimeline(activePortalTaskID());
        }
      }
    },
  });

  // Fallback poll while active task or linked session is busy in case reverse proxies buffer SSE frames.
  const pollTimer = setInterval(() => {
    const cur = activePortalTask();
    if (!cur) return;
    const tl = portalTimeline();
    const tlBusy = Boolean(tl && (!tl.taskId || tl.taskId === cur.id) && tl.busy);
    if (cur.status === "running" || tlBusy) {
      void refreshPortalInfo();
      void refreshActivePortalTimeline(cur.id);
    }
  }, 3000);

  releasePortal = () => {
    clearInterval(pollTimer);
    disconnect();
  };
  return () => {
    if (generation === portalGeneration) stopTesterPortal();
  };
}

export async function uploadTesterAttachment(file: File): Promise<IntakeAttachmentRef> {
  const tok = portalToken();
  if (!tok) throw new Error("Missing tester token");
  if (portalAuthFailed()) throw new Error("Inactive tester link");
  return portalRequest(requireIntakeAPI().uploadPortalFile(tok, file));
}

export async function submitTesterNewTask(input: {
  title: string;
  description: string;
  steps?: string;
  attachmentIds?: string[];
}): Promise<IntakeTaskItem> {
  const tok = portalToken();
  if (!tok) throw new Error("Missing tester token");
  if (portalAuthFailed()) throw new Error("Inactive tester link");
  const snapshot = portalSnapshotEpoch;
  const created = await portalRequest(requireIntakeAPI().submitPortalTask(tok, input));
  if (snapshot !== portalSnapshotEpoch) return created;
  setPortalTasks((prev) => [created, ...prev.filter((item) => item.id !== created.id)]);
  selectPortalTask(created.id);
  return created;
}

export async function submitTesterTaskFeedback(input: {
  taskId: string;
  action: "pass" | "reopen" | "comment";
  text?: string;
  attachmentIds?: string[];
}): Promise<IntakeTaskItem> {
  const tok = portalToken();
  if (!tok) throw new Error("Missing tester token");
  if (portalAuthFailed()) throw new Error("Inactive tester link");
  const snapshot = portalSnapshotEpoch;
  const updated = await portalRequest(requireIntakeAPI().submitPortalFeedback(tok, input));
  if (snapshot !== portalSnapshotEpoch) return updated;
  setPortalTasks((prev) =>
    prev.map((item) => (item.id === updated.id ? updated : item))
  );
  return updated;
}
