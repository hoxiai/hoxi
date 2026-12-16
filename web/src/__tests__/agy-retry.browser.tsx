import { render } from "solid-js/web";
import { AssistantErrorCard } from "../components/timeline/assistant-error-card";
import { t } from "../i18n";
import { hoxiAPI } from "../services/api";
import { runnerAPI, type AgyChannelStatus } from "../services/runner-api";
import type { MessageInfo } from "../services/sse-types";
import { fetchAgyChannel, setWorkspace } from "../store/workspace";

const settle = () => new Promise<void>((resolve) => setTimeout(resolve, 0));
function check(ok: unknown, msg: string) { if (!ok) throw new Error(msg); }

export async function runBrowserTest() {
  const realNow = Date.now, start = realNow();
  let now = start;
  Date.now = () => now;
  const sid = "ses_agy_cooldown_card";
  const agy = { providerID: "antigravity", modelID: "gemini-4-neon-xhigh" };
  const other = { providerID: "codex", modelID: "gpt-5" };
  const error: MessageInfo = { id: "msg_failed", parentID: "msg_user", sessionID: sid, role: "assistant", ...agy,
    time: { created: start - 600_000 }, error: { name: "RunnerError", data: { kind: "regionCooldown", retryAfterMs: 0, message: "local block" } } };
  const user: MessageInfo = { id: "msg_user", sessionID: sid, role: "user", time: { created: start - 600_001 } };
  setWorkspace("sessions", [{ id: sid, runtime: "antigravity", title: "Retry", directory: "/repo", time: { created: 1, updated: 1 } }]);
  setWorkspace("aiBySession", sid, { agent: "build", model: { ...agy } });
  setWorkspace("activeSessionID", sid);
  setWorkspace("providers", [agy, other].map((m) => ({ id: m.providerID, source: "runner", name: m.providerID,
    models: { [m.modelID]: { id: m.modelID, name: m.modelID } } })));
  setWorkspace("connectedProviders", [agy.providerID, other.providerID]);
  setWorkspace("messagesBySession", sid, [{ info: user, parts: [
    { id: "prt_text", type: "text", sessionID: sid, messageID: user.id, text: "check the project" },
  ] }, { info: error, parts: [] }]);
  let status: AgyChannelStatus = { strictProxy: false, probing: false, cooldownUntil: now + 92_000 };
  let fail = false, reads = 0, sends = 0, alias = true, hold = false;
  let release = () => {};
  const origChannel = runnerAPI.agyChannel, origSend = hoxiAPI.sendPromptAsync;
  runnerAPI.agyChannel = async (change, model) => {
    reads++;
    if (hold) await new Promise<void>((resolve) => { release = resolve; });
    if (fail) throw new Error("offline");
    if (change && "reset" in change) status = { ...status, probing: false, cooldownUntil: 0 };
    return { ...status, usesAgy: model ? alias : true };
  };
  hoxiAPI.sendPromptAsync = async () => { sends++; return undefined as never; };
  const origFetch = window.fetch;
  window.fetch = async () => new Response("{}", { headers: { "Content-Type": "application/json" } });
  const host = document.createElement("div");
  document.body.append(host);
  const dispose = render(() => <AssistantErrorCard info={error} />, host);
  const button = (label: string) => {
    const b = [...host.querySelectorAll("button")].find((el) => el.textContent?.trim() === label);
    if (!b) throw new Error(`Missing ${label}: ${host.textContent}`);
    return b;
  };
  const results: string[] = [];
  try {
    await settle();
    check(button(t("timeline.agyCooldownRemaining", { time: "1:32" })).disabled, "same channel should be disabled");
    check(!button(t("timeline.switchRecommendedModel", { provider: other.providerID, model: other.modelID })).disabled, "fallback should be available");
    check(host.querySelector("summary")?.textContent?.trim() === t("timeline.agyLocalDetails"), "local rejection mislabeled");
    now += 92_000;
    status.probing = true;
    await new Promise((resolve) => setTimeout(resolve, 1100));
    check(button(t("settings.cliProbing")).disabled, "another session owns the probe");
    await fetchAgyChannel({ reset: true });
    await settle();
    check(!button(t("timeline.agyRetry")).disabled, "reset should enable retry immediately");
    results.push("live deadline, expiry during another probe, local details, independent fallback and settings reset");

    fail = true;
    button(t("timeline.agyRetry")).click();
    await settle();
    fail = false;
    button(t("timeline.agyRefreshChannel")).click();
    await settle();
    check(!button(t("timeline.agyRetry")).disabled, "status refresh should restore manual retry");
    status.cooldownUntil = now + 90_000;
    button(t("timeline.agyRetry")).click();
    await settle();
    check(button(t("timeline.agyCooldownRemaining", { time: "1:30" })).disabled, "late cooldown was ignored");
    results.push("click rechecks the live gate; failed status reads are refreshable");

    const gemini = { providerID: "gemini-cli", modelID: "gemini-auto" };
    setWorkspace("aiBySession", sid, "model", gemini);
    await settle();
    check(button(t("timeline.agyCooldownRemaining", { time: "1:30" })).disabled, "agy alias bypassed pause");
    alias = false;
    window.dispatchEvent(new Event("focus"));
    await settle();
    check(!button(t("timeline.retryWithModel", { model: gemini.modelID })).disabled, "standalone Gemini should be available");
    hold = true;
    button(t("timeline.retryWithModel", { model: gemini.modelID })).click();
    setWorkspace("aiBySession", sid, "model", other);
    release();
    await settle();
    check(!button(t("timeline.retryWithModel", { model: other.modelID })).disabled, "independent selected model blocked");
    check(!host.textContent?.includes(t("timeline.switchRecommendedModel", { provider: other.providerID, model: other.modelID })), "duplicate fallback for selected model");
    const before = reads;
    window.dispatchEvent(new Event("focus"));
    await settle();
    check(reads === before && sends === 0, "stale retry or listener survived model switch");
    results.push("Gemini alias vs standalone, switching providers during preflight, no automatic resend");
    hold = false;
    status.cooldownUntil = now - 1;
    setWorkspace("aiBySession", sid, "model", agy);
    await settle();
    check(sends === 0, "expiry sent a prompt");
    button(t("timeline.agyRetry")).click();
    for (let i = 0; i < 30 && !sends; i++) await settle();
    check(sends === 1, "manual retry after expiry should send once");
    results.push("expired historical error remains retryable; only an explicit click resends");
    return results;
  } finally {
    dispose(); host.remove(); Date.now = realNow;
    runnerAPI.agyChannel = origChannel; hoxiAPI.sendPromptAsync = origSend; window.fetch = origFetch;
  }
}
