import { hoxiAPI } from "../services/api";
import { resolveErrorCardViewState } from "../components/timeline/assistant-error-card-state";
import {
  captureCLIBackupPlan, clearAutoFailoverPending, clearTurnDispatchState, cliBackupCandidates,
  decideAutoFailover, dispatchSessionPrompt, getTurnDispatchState, handleSessionErrorEvent,
  handleSessionRetryStatus, isStaleCLIEvent, rememberTurnDispatch, resetCLIBackupRules,
  selectNextDispatchTarget, setWorkspace, updateCLIBackupRule, workspace, type TurnDispatchState,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

const sid = "ses_cli_fallback_test";
const dir = "/repo/.hoxi/worktrees/cli-test";
const source = "antigravity";
const first = { providerID: source, modelID: "gemini-4-neon-xhigh" };
const targets = ["codex/gpt-5", "claude-code/sonnet", "other/model/large"];
const failed = (id: string, kind = "regionUnavailable", safe = true) => ({
  name: "RunnerError", data: { kind, cliRequestId: id, cliCanFallback: safe },
});

function setup() {
  resetCLIBackupRules();
  const model = (id: string) => ({ id, name: id, capabilities: { toolcall: true } });
  setWorkspace("providers", [
    { id: source, source: "runner", name: source, models: { [first.modelID]: model(first.modelID) } },
    { id: "gemini-cli", name: "Gemini", source: "runner", models: { m: model("m") } },
    { id: "codex", name: "Codex", source: "runner", models: { "gpt-5": model("gpt-5") } },
    { id: "claude-code", source: "runner", name: "Claude", models: { sonnet: model("sonnet") } },
    { id: "other", name: "Other", models: { "model/large": model("model/large") } },
    { id: "not-connected", name: "Offline", models: { m: model("m") } },
  ]);
  setWorkspace("connectedProviders", [source, "gemini-cli", "codex", "claude-code", "other"]);
  setWorkspace("sessions", [{ id: sid, directory: dir, runtime: source, title: "Recovery", time: { created: 1, updated: 1 } }]);
  setWorkspace("aiBySession", sid, { agent: "build", model: first, effort: "xhigh" });
  setWorkspace("activeSessionID", sid);
  setWorkspace("statusBySession", sid, { type: "idle" });
  setWorkspace("messagesBySession", sid, []);
}

function cleanup() {
  resetCLIBackupRules();
  clearAutoFailoverPending(sid);
  clearTurnDispatchState(sid);
  setWorkspace("statusBySession", sid, { type: "idle" });
}

describe("CLI channel fallback", () => {
  it("distinguishes region restrictions from validation, proxy and effort errors", () => {
    for (const kind of ["badRequest", "unsupportedEffort", "proxyUnavailable"]) {
      assertEqual(decideAutoFailover(failed("a", kind), 1).failover, false);
    }
    for (const faultKind of ["regionUnavailable", "regionCooldown"]) {
      assertDeepEqual(decideAutoFailover(failed("a", faultKind), 1), {
        failover: true, penalize: false, reason: "region",
      });
      const view = resolveErrorCardViewState({ kind: "api", faultKind, superseded: false,
        hasSelectedModel: true, hasFallbackModel: true, rawErrorMessage: "LOCATION_NOT_ELIGIBLE" });
      assertEqual(view.actions[0]?.id, "fallback");
      assertEqual(view.rawDetails, "LOCATION_NOT_ELIGIBLE");
      const selected = resolveErrorCardViewState({ kind: "api", faultKind, superseded: false,
        hasSelectedModel: true, hasFallbackModel: true, selectedIsFallback: true });
      assertDeepEqual(selected.actions, [{ id: "retryModel", primary: true }, { id: "diagnostics", primary: false }]);
    }

    assertDeepEqual(decideAutoFailover(failed("a", "modelCatalogUnavailable"), 121_000), {
      failover: true, penalize: true, reason: "server",
    });
    const catalogView = resolveErrorCardViewState({
      kind: "api",
      faultKind: "modelCatalogUnavailable",
      superseded: false,
      hasSelectedModel: true,
      hasFallbackModel: true,
      rawErrorMessage: 'invalid model selection (--model "gemini-4-neon-xhigh" --effort ""): model gemini-4-neon-xhigh is not recognized as a known model or custom model in settings',
    });
    assertEqual(catalogView.tone, "notice");
    assertEqual(
      catalogView.rawDetails,
      'invalid model selection (--model "gemini-4-neon-xhigh" --effort ""): model gemini-4-neon-xhigh is not recognized as a known model or custom model in settings'
    );
    assertDeepEqual(catalogView.actions, [
      { id: "retryModel", primary: true },
      { id: "reloadCatalog", primary: false },
      { id: "fallback", primary: false },
      { id: "diagnostics", primary: false },
    ]);
    const catalogSuperseded = resolveErrorCardViewState({
      kind: "api",
      faultKind: "modelCatalogUnavailable",
      superseded: true,
      hasSelectedModel: true,
      hasFallbackModel: true,
    });
    assertDeepEqual(catalogSuperseded.actions, [{ id: "diagnostics", primary: false }]);
  });

  it("requires live consent, terminal proof, exact request and directory; ignores retry countdowns", () => {
    setup();
    try {
      assertEqual(captureCLIBackupPlan(sid, source, dir), undefined);
      assertTrue(updateCLIBackupRule(source, { enabled: true, targets }));
      assertDeepEqual(cliBackupCandidates(source).map((m) => `${m.providerID}/${m.modelID}`), targets);
      const state: TurnDispatchState = {
        poolID: "", target: first, requestID: "current", promptText: "task", sameModelRetries: 0,
        cliPlan: captureCLIBackupPlan(sid, source, dir), triedKeys: new Set([`${source}/${first.modelID}`]),
        backendRetried: false, dispatchedAt: Date.now(),
      };
      for (const err of [failed("old"), failed("current", "regionUnavailable", false), failed("current", "aborted"),
        failed("current", "outcome_unknown"), failed("current", "policy"), failed("current", "context"),
        { name: "RunnerError", data: { kind: "server" } }]) {
        assertEqual(selectNextDispatchTarget(sid, err, state), null);
      }
      assertEqual(selectNextDispatchTarget(sid, failed("current"), { ...state, subagent: "review" }), null);
      rememberTurnDispatch(sid, { ...state, poolID: "free" });
      assertEqual(handleSessionRetryStatus(sid, { type: "retry", message: "429", attempt: 2, next: Date.now() + 1000 }), false);
      assertEqual(selectNextDispatchTarget(sid, failed("current", "rateLimit", false), getTurnDispatchState(sid)!), null);
      assertEqual(selectNextDispatchTarget(sid, failed("current", "modelCatalogUnavailable", true), state)?.cliBackup, true);
      assertEqual(selectNextDispatchTarget(sid, failed("current", "modelCatalogUnavailable", false), state), null);
      setWorkspace("sessions", 0, "directory", "/different");
      assertEqual(selectNextDispatchTarget(sid, failed("current"), state), null);
      setWorkspace("sessions", 0, "directory", dir);
      updateCLIBackupRule(source, { enabled: false, targets });
      assertEqual(selectNextDispatchTarget(sid, failed("current"), state), null);
    } finally { cleanup(); }
  });

  it("hands an empty failed turn to authorized backups once each, retaining its worktree and rejecting stale SSE", async () => {
    setup();
    const original = { sendPromptAsync: hoxiAPI.sendPromptAsync, summarizeSessionTitle: hoxiAPI.summarizeSessionTitle };
    const sends: Array<NonNullable<Parameters<typeof hoxiAPI.sendPromptAsync>[2]>> = [];
    try {
      updateCLIBackupRule(source, { enabled: true, targets });
      hoxiAPI.summarizeSessionTitle = async () => ({ ok: true, title: "Recovery" });
      hoxiAPI.sendPromptAsync = async (id, text, opts) => {
        assertEqual(id, sid);
        assertEqual(text, "check the project");
        assertEqual(opts?.directory, dir);
        sends.push(opts!);
        return undefined as never;
      };
      await dispatchSessionPrompt("check the project", sid, { forceImmediate: true });
      const id = sends[0].clientRequestId!;
      await handleSessionErrorEvent(sid, failed(id));
      assertEqual(sends.length, 2);
      assertEqual(sends[1].runtime, "codex");
      assertEqual(sends[1].continueTask, true);
      assertEqual(sends[1].variant, undefined);
      assertTrue(isStaleCLIEvent(sid, id));
      await handleSessionErrorEvent(sid, failed(id));
      assertEqual(sends.length, 2);
      await handleSessionErrorEvent(sid, failed(sends[1].clientRequestId!, "quota"));
      assertEqual(sends[2].runtime, "claude-code");
      await handleSessionErrorEvent(sid, failed(sends[2].clientRequestId!, "server"));
      assertEqual(sends[3].model?.modelID, "model/large");
      assertEqual(new Set(sends.map((s) => s.clientRequestId)).size, 4);
      assertEqual(workspace.aiBySession[sid].model?.providerID, source);
    } finally {
      Object.assign(hoxiAPI, original);
      cleanup();
    }
  });
});
