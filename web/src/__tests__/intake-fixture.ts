import { requestJSON, withDir } from "../services/http";
import { intakeAPI, type IntakeAPI, type IntakeTaskItem } from "../services/intake-api";
import { registerIntakeAPI } from "../store/intake";

function unexpected(): never {
  throw new Error("Unexpected QA fixture call");
}

// Keep the store's ordering and polling tests independent of a Work checkout.
export function installIntakeFixture(overrides: Partial<IntakeAPI> = {}): () => void {
  const previous = intakeAPI;
  registerIntakeAPI({
    async listTasks(directory) {
      const res = await requestJSON<{ tasks: IntakeTaskItem[] }>(withDir("/api/hoxi/intake/tasks", directory));
      return res.tasks;
    },
    updateTaskStatus: (payload) => requestJSON("/api/hoxi/intake/tasks/status", {
      method: "POST", body: JSON.stringify(payload),
    }),
    listLinks: unexpected, createLink: unexpected, updateLink: unexpected, deleteLink: unexpected,
    approveTask: unexpected, getPortalInfo: unexpected, getPortalTimeline: unexpected,
    uploadPortalFile: unexpected, submitPortalTask: unexpected, submitPortalFeedback: unexpected,
    connectPortalStream: unexpected,
    ...overrides,
  });
  return () => registerIntakeAPI(previous);
}
