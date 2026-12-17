import { render } from "solid-js/web";
import { AssistantErrorCard } from "../components/timeline/assistant-error-card";
import { t } from "../i18n";
import { hoxiAPI } from "../services/api";
import { runnerAPI } from "../services/runner-api";
import type { MessageInfo } from "../services/sse-types";
import { setWorkspace } from "../store/workspace";

const settle = () => new Promise<void>((resolve) => setTimeout(resolve, 0));
function check(ok: unknown, msg: string) { if (!ok) throw new Error(msg); }

export async function runBrowserTest() {
  const agy = { providerID: "antigravity", modelID: "gemini-4-neon-xhigh" };
  const other = { providerID: "codex", modelID: "gpt-5" };
  const gemini = { providerID: "gemini-cli", modelID: "gemini-auto" };
  setWorkspace("providers", [agy, other].map((m) => ({ id: m.providerID, source: "runner", name: m.providerID,
    models: { [m.modelID]: { id: m.modelID, name: m.modelID } } })));
  setWorkspace("connectedProviders", [agy.providerID, other.providerID]);

  const origChannel = runnerAPI.agyChannel, origSend = hoxiAPI.sendPromptAsync, origFetch = window.fetch;
  let reads = 0;
  const sends: string[] = [];
  runnerAPI.agyChannel = async () => { reads++; throw new Error("settings unavailable"); };
  hoxiAPI.sendPromptAsync = async (id, text, opts) => {
    sends.push(`${id}:${opts?.runtime}:${opts?.model?.modelID}:${text}`);
    return undefined as never;
  };
  window.fetch = async () => new Response("{}", { headers: { "Content-Type": "application/json" } });
  const host = document.createElement("div");
  document.body.append(host);
  const button = (label: string) => {
    const b = [...host.querySelectorAll("button")].find((el) => el.textContent?.trim() === label);
    if (!b) throw new Error(`Missing ${label}: ${host.textContent}`);
    return b;
  };
  const retry = (model: string) => button(t("timeline.retryWithModel", { model }));
  const fallback = t("timeline.switchRecommendedModel", { provider: other.providerID, model: other.modelID });
  const results: string[] = [];
  try {
    for (const kind of ["regionUnavailable", "regionCooldown"]) {
      const legacy = kind === "regionCooldown";
      const sid = `ses_agy_${kind}`;
      const start = Date.now();
      const user: MessageInfo = { id: "msg_user", sessionID: sid, role: "user", time: { created: start - 1 } };
      const error: MessageInfo = { id: "msg_failed", parentID: user.id, sessionID: sid, role: "assistant", ...agy,
        time: { created: start }, error: { name: "RunnerError", data: legacy
          ? { kind, retryAfterMs: 120_000, message: "local block" }
          : { kind, message: "LOCATION_NOT_ELIGIBLE" } } };
      setWorkspace("sessions", [{ id: sid, runtime: "antigravity", title: "Retry", directory: "/repo", time: { created: 1, updated: 1 } }]);
      setWorkspace("aiBySession", sid, { agent: "build", model: { ...agy } });
      setWorkspace("activeSessionID", sid);
      setWorkspace("messagesBySession", sid, [{ info: user, parts: [
        { id: "prt_text", type: "text", sessionID: sid, messageID: user.id, text: "check the project" },
      ] }, { info: error, parts: [] }]);
      const before = sends.length;
      const dispose = render(() => <AssistantErrorCard info={error} />, host);
      try {
        check(host.textContent?.includes(t(legacy ? "timeline.agyNotSentTitle" : "timeline.agyRegionTitle")), "wrong error title");
        check(host.querySelector("summary")?.textContent?.trim() === t(legacy ? "timeline.agyLocalDetails" : "timeline.autoFailoverShowError"), "wrong error source");
        check(!retry(agy.modelID).disabled && !button(fallback).disabled, "manual retry and fallback should be immediate");
        setWorkspace("statusBySession", sid, { type: "busy" });
        check(retry(agy.modelID).disabled, "cannot submit twice while the session is busy");
        setWorkspace("statusBySession", sid, { type: "idle" });
        setWorkspace("aiBySession", sid, "model", gemini);
        check(!retry(gemini.modelID).disabled, "Gemini retry blocked");
        setWorkspace("aiBySession", sid, "model", other);
        check(!retry(other.modelID).disabled && !host.textContent?.includes(fallback), "selected fallback duplicated");
        setWorkspace("aiBySession", sid, "model", agy);
        window.dispatchEvent(new Event("focus"));
        await settle();
        check(sends.length === before && reads === 0, "render, focus or selection triggered a request");
        const submit = retry(agy.modelID);
        submit.click();
        submit.click();
        for (let i = 0; i < 30 && sends.length === before; i++) await settle();
        await settle();
        check(reads === 0, "retry queried channel status");
        check(sends.length === before + 1 && sends[before] === `${sid}:antigravity:${agy.modelID}:check the project`, `unexpected sends: ${sends}`);
        results.push(`${kind}: immediate manual retry, no preflight or automatic resend, one submission on double-click`);
      } finally {
        dispose();
      }
    }
    return results;
  } finally {
    host.remove();
    runnerAPI.agyChannel = origChannel; hoxiAPI.sendPromptAsync = origSend; window.fetch = origFetch;
  }
}
