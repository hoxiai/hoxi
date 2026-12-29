// web/src/__tests__/session-error-recovery.test.ts
import { reconcile } from "solid-js/store";
import { hoxiAPI } from "../services/api";
import { isPermanentRetryMessage, selectNextDispatchTarget } from "../store/auto-failover";
import {
  clearAutoFailoverPending,
  clearTurnDispatchState,
  decideAutoFailover,
  dispatchSessionPrompt,
  findAutoFailoverNotice,
  handleSessionErrorEvent,
  isUpstreamRequestCanceled,
  isUserAbortError,
  recordAutoFailover,
  retryLastUserPrompt,
  setWorkspace,
  workspace,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

describe("session error recovery on single-model turns", () => {
  it("keeps policy rejections out of retries, pending model switches and provider health", async () => {
    const { resolveErrorCardViewState } = await import("../components/timeline/assistant-error-card");
    const wrapped = "HTTP 502: ChatGPT Codex error (cyber_policy): blocked";
    assertTrue(isPermanentRetryMessage(wrapped));
    assertEqual(isPermanentRetryMessage("HTTP 502: Bad Gateway"), false);
    for (const data of [
      { kind: "policy", message: "blocked" },
      { kind: "server", message: wrapped, statusCode: 502, isRetryable: true },
      { kind: "server", message: "HTTP 502: content_policy_violation: blocked", statusCode: 502, isRetryable: true },
      { kind: "server", message: "HTTP 502: content_filter: blocked", statusCode: 502, isRetryable: true },
      { message: "This content was flagged for possible cybersecurity risk.", statusCode: 502 },
    ]) {
      const error = { name: "APIError", data };
      assertDeepEqual(decideAutoFailover(error, 100), { failover: false, penalize: false, reason: "other" });
      assertEqual(selectNextDispatchTarget("ses_policy", error, {
        poolID: "test-pool",
        target: { providerID: "a", modelID: "m" },
        manualModel: { providerID: "b", modelID: "m" },
        promptText: "Task",
        triedKeys: new Set(["a/m"]),
        sameModelRetries: 0,
        backendRetried: false,
        dispatchedAt: Date.now(),
      }), null);
      const view = resolveErrorCardViewState({
        kind: "api", faultKind: data.kind, rawErrorMessage: data.message,
        superseded: false, hasSelectedModel: true, hasFallbackModel: true,
      });
      assertEqual(view.tone, "notice");
      assertEqual(view.showHealthBadge, false);
      assertEqual(view.rawDetails, data.message);
      assertDeepEqual(view.actions, [{ id: "diagnostics", primary: false }]);
    }

    // 401/403 account errors with generic policy words must stay auth (never swallowed as prompt policy).
    for (const authData of [
      { kind: "auth", statusCode: 403, message: "Forbidden: account disabled under safety policy" },
      { kind: "auth", statusCode: 401, message: "Unauthorized: content policy check failed" },
      { kind: "server", statusCode: 502, message: "HTTP 502: upstream safety policy gateway timeout" },
    ]) {
      const decision = decideAutoFailover({ name: "APIError", data: authData }, 100);
      assertEqual(decision.failover, true, `expected ${authData.kind} error to remain eligible for failover`);
      assertEqual(decision.reason, authData.kind === "auth" ? "auth" : "server");
    }
  });

  it("surfaces an exhausted model reply instead of resending the turn", () => {
    const error = {
      name: "NativeAgentError",
      data: { kind: "no_turn_replay", isRetryable: false, message: "model returned no reply text or tool calls after retry" },
    };
    assertEqual(decideAutoFailover(error, 100).failover, false);
    assertEqual(selectNextDispatchTarget("ses_empty_reply", error, {
      poolID: "test-pool",
      target: { providerID: "model-a", modelID: "m" },
      manualModel: { providerID: "model-b", modelID: "m" },
      promptText: "Original task",
      triedKeys: new Set(["model-a/m"]),
      sameModelRetries: 0,
      backendRetried: false,
      dispatchedAt: Date.now(),
    }), null);
  });

  it("attaches error turn after a failed follow-up prompt without swallowing the user prompt or overwriting prior assistant turns", async () => {
    const sid = "ses_followup_error_keep";
    const orig = {
      send: hoxiAPI.sendPromptAsync,
      msgs: hoxiAPI.getMessages,
      diff: hoxiAPI.getSessionDiff,
      ren: hoxiAPI.renameSession,
      sum: hoxiAPI.summarizeSessionTitle,
    };
    try {
      const priorTurns = [
        {
          info: { id: "msg_u_prior", sessionID: sid, role: "user" as const, time: { created: 1000 } },
          parts: [{ id: "prt_u_prior", sessionID: sid, messageID: "msg_u_prior", type: "text" as const, text: "initial request" }],
        },
        {
          info: {
            id: "msg_a_prior",
            sessionID: sid,
            role: "assistant" as const,
            parentID: "msg_u_prior",
            time: { created: 1005, completed: 1010 },
            error: { name: "OldError", data: { message: "prior turn warning" } },
          },
          parts: [{ id: "prt_a_prior", sessionID: sid, messageID: "msg_a_prior", type: "text" as const, text: "prior answer" }],
        },
      ];
      hoxiAPI.getMessages = async () => structuredClone(priorTurns);
      hoxiAPI.getSessionDiff = async () => [];
      hoxiAPI.renameSession = async () => ({ ok: true } as never);
      hoxiAPI.summarizeSessionTitle = async () => ({ ok: false, title: "" });

      const sentTexts: string[] = [];
      hoxiAPI.sendPromptAsync = async (_id, text) => {
        sentTexts.push(text);
      };

      setWorkspace("providers", [
        { id: "openai", name: "OpenAI", models: { "gpt-5": { id: "gpt-5", name: "GPT-5" } } },
      ]);
      setWorkspace("connectedProviders", ["openai"]);
      setWorkspace("sessions", [{ id: sid, title: "Followup", time: { created: 1, updated: 1 } } as never]);
      setWorkspace("activeSessionID", sid);
      setWorkspace("aiBySession", sid, {
        agent: "build",
        model: { providerID: "openai", modelID: "gpt-5" },
        effort: "",
      });
      setWorkspace("messagesBySession", sid, structuredClone(priorTurns));

      await dispatchSessionPrompt("follow-up question after crash", sid, { forceImmediate: true });
      assertDeepEqual(sentTexts, ["follow-up question after crash"]);

      // Non-retryable error on single-model prompt settles immediately via loadSessionMessages + error card.
      await handleSessionErrorEvent(sid, {
        name: "ProviderModelNotFoundError",
        data: { message: "Model not found: openai/gpt-5", statusCode: 500, kind: "model" },
      });

      const turns = workspace.messagesBySession[sid] ?? [];
      assertEqual(turns.length, 4, "prior user + prior assistant + new user + new assistant error");
      assertEqual(turns[1].info.error?.name, "OldError", "prior assistant error must stay untouched");
      assertEqual(turns[2].info.role, "user");
      const userText = turns[2].parts.find((p) => p.type === "text");
      assertEqual(userText && userText.type === "text" ? userText.text : "", "follow-up question after crash");
      assertEqual(turns[3].info.role, "assistant");
      assertEqual(turns[3].info.error?.name, "ProviderModelNotFoundError");
      assertEqual(turns[3].info.error?.data?.message, "Model not found: openai/gpt-5");

      // Clicking retry must resend the failed follow-up prompt rather than the older turn,
      // while replacing the empty failed tail in place instead of stacking duplicate user bubbles.
      await retryLastUserPrompt(sid);
      assertDeepEqual(sentTexts, ["follow-up question after crash", "follow-up question after crash"]);
      const retriedTurns = workspace.messagesBySession[sid] ?? [];
      assertEqual(retriedTurns.length, 3, "prior user + prior assistant + single replaced optimistic user turn");
      assertEqual(retriedTurns[2].info.role, "user");
    } finally {
      clearAutoFailoverPending(sid);
      clearTurnDispatchState(sid);
      Object.assign(hoxiAPI, {
        sendPromptAsync: orig.send,
        getMessages: orig.msgs,
        getSessionDiff: orig.diff,
        renameSession: orig.ren,
        summarizeSessionTitle: orig.sum,
      });
      setWorkspace("activeSessionID", null);
      setWorkspace("sessions", []);
      setWorkspace("aiBySession", reconcile({}));
      setWorkspace("messagesBySession", reconcile({}));
      setWorkspace("statusBySession", reconcile({}));
    }
  });

  it("reconstructs missing user turn from dispatch state if optimistic bubble was cleared before error settled", async () => {
    const sid = "ses_followup_error_reconstruct";
    const orig = {
      send: hoxiAPI.sendPromptAsync,
      msgs: hoxiAPI.getMessages,
      diff: hoxiAPI.getSessionDiff,
      sum: hoxiAPI.summarizeSessionTitle,
    };
    try {
      const now = Date.now();
      const priorTurns = [
        {
          info: { id: "msg_u_same_ms", sessionID: sid, role: "user" as const, time: { created: now } },
          parts: [{ id: "prt_u_same_ms", sessionID: sid, messageID: "msg_u_same_ms", type: "text" as const, text: "older prompt" }],
        },
        {
          info: { id: "msg_a_same_ms", sessionID: sid, role: "assistant" as const, time: { created: now, completed: now } },
          parts: [{ id: "prt_a_same_ms", sessionID: sid, messageID: "msg_a_same_ms", type: "text" as const, text: "older reply" }],
        },
      ];
      hoxiAPI.getMessages = async () => structuredClone(priorTurns);
      hoxiAPI.getSessionDiff = async () => [];
      hoxiAPI.summarizeSessionTitle = async () => ({ ok: false, title: "" });
      hoxiAPI.sendPromptAsync = async () => {};

      setWorkspace("providers", [
        { id: "openai", name: "OpenAI", models: { "gpt-5": { id: "gpt-5", name: "GPT-5" } } },
      ]);
      setWorkspace("connectedProviders", ["openai"]);
      setWorkspace("sessions", [{ id: sid, title: "Reconstruct", time: { created: 1, updated: 1 } } as never]);
      setWorkspace("activeSessionID", sid);
      setWorkspace("aiBySession", sid, {
        agent: "build",
        model: { providerID: "openai", modelID: "gpt-5" },
        effort: "",
      });
      setWorkspace("messagesBySession", sid, structuredClone(priorTurns));

      await dispatchSessionPrompt("second prompt", sid, { forceImmediate: true });
      // Simulate external snapshot replacing messagesBySession with only priorTurns before error arrives.
      setWorkspace("messagesBySession", sid, structuredClone(priorTurns));

      await handleSessionErrorEvent(sid, {
        name: "ContextOverflowError",
        data: { message: "prompt is too long", statusCode: 400, kind: "context" },
      });

      const turns = workspace.messagesBySession[sid] ?? [];
      assertEqual(turns.length, 4);
      assertEqual(turns[1].info.error, undefined, "prior assistant turn must not absorb new turn error");
      assertEqual(turns[2].info.role, "user");
      const textPart = turns[2].parts.find((p) => p.type === "text");
      assertEqual(textPart && textPart.type === "text" ? textPart.text : "", "second prompt");
      assertEqual(turns[3].info.role, "assistant");
      assertEqual(turns[3].info.error?.name, "ContextOverflowError");
    } finally {
      clearAutoFailoverPending(sid);
      clearTurnDispatchState(sid);
      Object.assign(hoxiAPI, {
        sendPromptAsync: orig.send,
        getMessages: orig.msgs,
        getSessionDiff: orig.diff,
        summarizeSessionTitle: orig.sum,
      });
      setWorkspace("activeSessionID", null);
      setWorkspace("sessions", []);
      setWorkspace("aiBySession", reconcile({}));
      setWorkspace("messagesBySession", reconcile({}));
      setWorkspace("statusBySession", reconcile({}));
    }
  });

  it("suppresses stale error card if a new prompt is dispatched while getMessages is in flight", async () => {
    const sid = "ses_stale_error_suppressed";
    const orig = {
      send: hoxiAPI.sendPromptAsync,
      msgs: hoxiAPI.getMessages,
      diff: hoxiAPI.getSessionDiff,
      sum: hoxiAPI.summarizeSessionTitle,
    };
    try {
      let triggeredNewPrompt = false;
      hoxiAPI.getSessionDiff = async () => [];
      hoxiAPI.summarizeSessionTitle = async () => ({ ok: false, title: "" });
      hoxiAPI.sendPromptAsync = async () => {};
      hoxiAPI.getMessages = async () => {
        if (!triggeredNewPrompt) {
          triggeredNewPrompt = true;
          await dispatchSessionPrompt("fresh prompt during reload", sid, { forceImmediate: true });
        }
        return [];
      };

      setWorkspace("providers", [
        { id: "openai", name: "OpenAI", models: { "gpt-5": { id: "gpt-5", name: "GPT-5" } } },
      ]);
      setWorkspace("connectedProviders", ["openai"]);
      setWorkspace("sessions", [{ id: sid, title: "Supersede", time: { created: 1, updated: 1 } } as never]);
      setWorkspace("activeSessionID", sid);
      setWorkspace("aiBySession", sid, {
        agent: "build",
        model: { providerID: "openai", modelID: "gpt-5" },
        effort: "",
      });

      await dispatchSessionPrompt("first failing prompt", sid, { forceImmediate: true });
      await handleSessionErrorEvent(sid, {
        name: "ContextOverflowError",
        data: { message: "prompt is too long", statusCode: 400, kind: "context" },
      });

      const turns = workspace.messagesBySession[sid] ?? [];
      assertTrue(
        !turns.some((t) => t.info.error?.name === "ContextOverflowError"),
        "stale error must not attach after a newer prompt has been dispatched"
      );
      assertEqual(workspace.statusBySession[sid]?.type, "busy");
    } finally {
      clearAutoFailoverPending(sid);
      clearTurnDispatchState(sid);
      Object.assign(hoxiAPI, {
        sendPromptAsync: orig.send,
        getMessages: orig.msgs,
        getSessionDiff: orig.diff,
        summarizeSessionTitle: orig.sum,
      });
      setWorkspace("activeSessionID", null);
      setWorkspace("sessions", []);
      setWorkspace("aiBySession", reconcile({}));
      setWorkspace("messagesBySession", reconcile({}));
      setWorkspace("statusBySession", reconcile({}));
    }
  });
});

describe("restrained AssistantErrorCard view state across all error classes", () => {
  it("shows new and historical upstream HTTP 499 errors but does not replay them", async () => {
    const { resolveErrorCardViewState } = await import("../components/timeline/assistant-error-card");
    const { t } = await import("../i18n");
    const now = Date.now();
    const from = { providerID: "test-provider", modelID: "test-model" };
    const info = { id: "msg_499", sessionID: "ses_499", role: "assistant" as const, time: { created: now }, ...from };
    recordAutoFailover({
      sessionID: info.sessionID, from, to: { providerID: "backup", modelID: "backup" }, reason: "server", at: now + 1,
    });
    assertTrue(Boolean(findAutoFailoverNotice(info)), "a nearby notice would otherwise match");
    const message = "HTTP 499: Request was canceled by the client";

    for (const kind of ["upstream_canceled", "aborted", "outcome_unknown"]) {
      const error = { name: "NativeAgentError", data: { statusCode: 499, kind, message } };
      assertEqual(isUserAbortError({ ...info, error }), false);
      assertEqual(findAutoFailoverNotice({ ...info, error }), undefined);
      assertDeepEqual(decideAutoFailover(error, 0), { failover: false, penalize: false, reason: "other" });
      const view = resolveErrorCardViewState({
        kind: "api",
        superseded: false,
        hasSelectedModel: true,
        hasFallbackModel: true,
        isUpstreamCanceled: isUpstreamRequestCanceled(error),
        rawErrorMessage: message,
      });
      assertEqual(view.title, t("timeline.upstreamCanceledTitle"));
      assertEqual(view.showStatusCode, true);
      assertEqual(view.rawDetails, message);
      assertDeepEqual(view.actions, [
        { id: "retryModel", primary: true },
        { id: "fallback", primary: false },
        { id: "diagnostics", primary: false },
      ]);
    }

    const localStop = { name: "MessageAbortedError", data: { kind: "aborted", message: "Aborted" } };
    assertEqual(isUserAbortError({ ...info, error: localStop }), true);
    assertEqual(decideAutoFailover(localStop, 0).failover, false);
  });

  it("denoises official & provider balance notices with stateful retry promotion", async () => {
    const { resolveErrorCardViewState } = await import("../components/timeline/assistant-error-card");
    const { locale, setLocale } = await import("../i18n");
    const prevLocale = locale();
    try {
      setLocale("en-US");
      const unchanged = resolveErrorCardViewState({
        kind: "officialBalance",
        superseded: false,
        hasSelectedModel: true,
        hasFallbackModel: true,
        points: 120.38,
        pointsIncreased: false,
        topUpInitiated: false,
      });
      assertEqual(unchanged.tone, "notice");
      assertEqual(unchanged.monoMessage, false);
      assertEqual(unchanged.showStatusCode, false);
      assertEqual(unchanged.showHealthBadge, false);
      assertEqual(unchanged.message, "Remaining 120.38 points — not enough for this request");
      assertDeepEqual(unchanged.actions, [
        { id: "topup", primary: true },
        { id: "fallback", primary: false },
      ]);

      const available = resolveErrorCardViewState({
        kind: "officialBalance",
        superseded: false,
        hasSelectedModel: true,
        hasFallbackModel: true,
        pointsIncreased: false,
        canClaim: true,
        topUpInitiated: false,
      });
      assertEqual(available.message, "Not enough points in this account for this request");
      assertDeepEqual(available.actions, [
        { id: "claim", primary: true },
        { id: "fallback", primary: false },
      ]);

      const toppedUp = resolveErrorCardViewState({
        kind: "officialBalance",
        superseded: false,
        hasSelectedModel: true,
        hasFallbackModel: false,
        points: 620.38,
        pointsIncreased: true,
        topUpInitiated: true,
      });
      assertEqual(toppedUp.message, "Points updated to 620.38 — ready to retry this request");
      assertDeepEqual(toppedUp.actions, [
        { id: "balanceRetry", primary: true },
        { id: "topup", primary: false },
        { id: "configure", primary: false },
      ]);

      const thirdParty = resolveErrorCardViewState({
        kind: "providerBalance",
        superseded: false,
        hasSelectedModel: true,
        hasFallbackModel: true,
      });
      assertEqual(thirdParty.tone, "notice");
      assertDeepEqual(thirdParty.actions, [
        { id: "fallback", primary: true },
        { id: "balanceRetry", primary: false },
        { id: "configure", primary: false },
      ]);
    } finally {
      setLocale(prevLocale);
    }
  });

  it("denoises overflow, model-not-loaded, stall, and auth/transient API errors without dead-click primaries", async () => {
    const { resolveErrorCardViewState } = await import("../components/timeline/assistant-error-card");
    const { locale, setLocale } = await import("../i18n");
    const prevLocale = locale();
    try {
      setLocale("en-US");

      // 1. Context overflow: single primary Compact & retry button, no diagnostics/configure/health chrome
      const overflow = resolveErrorCardViewState({
        kind: "overflow",
        superseded: false,
        hasSelectedModel: true,
        hasFallbackModel: true,
      });
      assertEqual(overflow.tone, "notice");
      assertEqual(overflow.showStatusCode, false);
      assertEqual(overflow.showHealthBadge, false);
      assertEqual(overflow.monoMessage, false);
      assertDeepEqual(overflow.actions, [{ id: "compactRetry", primary: true }]);

      // 2. Model not loaded: removes dead-click retryModel, promotes reloadAndRetry + fallback
      const modelMissing = resolveErrorCardViewState({
        kind: "model",
        superseded: false,
        hasSelectedModel: true,
        hasFallbackModel: true,
      });
      assertEqual(modelMissing.tone, "notice");
      assertEqual(modelMissing.showStatusCode, false);
      assertDeepEqual(modelMissing.actions, [
        { id: "reloadAndRetry", primary: true },
        { id: "fallback", primary: false },
      ]);

      // 3. Runner stall: hides health badge & configure keys, places Retry before Diagnostics
      const stall = resolveErrorCardViewState({
        kind: "stall",
        superseded: false,
        hasSelectedModel: true,
        hasFallbackModel: true,
      });
      assertEqual(stall.tone, "notice");
      assertEqual(stall.showHealthBadge, false);
      assertDeepEqual(stall.actions, [
        { id: "retryStall", primary: true },
        { id: "diagnostics", primary: false },
      ]);

      // 4. Generic API 401 Auth failure: promotes Configure Models & Keys first, then promotes retry after config opened
      const authInitial = resolveErrorCardViewState({
        kind: "api",
        superseded: false,
        hasSelectedModel: true,
        hasFallbackModel: true,
        isAuthError: true,
        configOpened: false,
        rawErrorName: "APIError",
        rawErrorMessage: "Invalid API key",
      });
      assertEqual(authInitial.tone, "danger");
      assertEqual(authInitial.monoMessage, true);
      assertEqual(authInitial.showStatusCode, true);
      assertEqual(authInitial.showHealthBadge, true);
      assertDeepEqual(authInitial.actions, [
        { id: "configure", primary: true },
        { id: "fallback", primary: false },
        { id: "diagnostics", primary: false },
      ]);

      const authAfterConfig = resolveErrorCardViewState({
        kind: "api",
        superseded: false,
        hasSelectedModel: true,
        hasFallbackModel: true,
        isAuthError: true,
        configOpened: true,
        rawErrorName: "APIError",
        rawErrorMessage: "Invalid API key",
      });
      assertDeepEqual(authAfterConfig.actions, [
        { id: "retryModel", primary: true },
        { id: "configure", primary: false },
        { id: "fallback", primary: false },
        { id: "diagnostics", primary: false },
      ]);

      // 5. Generic API 502 on degraded provider: promotes healthy fallback first, retryModel second, diagnostics last
      const degraded502 = resolveErrorCardViewState({
        kind: "api",
        superseded: false,
        hasSelectedModel: true,
        hasFallbackModel: true,
        isAuthError: false,
        isProviderDegraded: true,
        rawErrorName: "APIError",
        rawErrorMessage: "Bad gateway",
      });
      assertDeepEqual(degraded502.actions, [
        { id: "fallback", primary: true },
        { id: "retryModel", primary: false },
        { id: "diagnostics", primary: false },
      ]);

      // 6. Network / proxy EOF failure (e.g. agy loadCodeAssist EOF): calm notice copy with collapsible raw details
      const { decideAutoFailover } = await import("../store/auto-failover");
      const rawAgyEOF =
        'Eligibility check failed: Post "https://daily-cloudcode-pa.googleapis.com/v1internal:loadCodeAssist": EOF';
      const decision = decideAutoFailover(
        { name: "RunnerError", data: { message: rawAgyEOF, kind: "network", isRetryable: true } },
        0
      );
      assertEqual(decision.reason, "network");
      const networkEOF = resolveErrorCardViewState({
        kind: "api",
        superseded: false,
        hasSelectedModel: true,
        hasFallbackModel: true,
        isAuthError: false,
        isNetworkError: decision.reason === "network",
        isProviderDegraded: false,
        rawErrorName: "RunnerError",
        rawErrorMessage: rawAgyEOF,
      });
      assertEqual(networkEOF.tone, "notice");
      assertEqual(networkEOF.title, "Network connection interrupted");
      assertEqual(networkEOF.monoMessage, false);
      assertEqual(networkEOF.rawDetails, rawAgyEOF);
      assertEqual(networkEOF.showHealthBadge, true);
      assertDeepEqual(networkEOF.actions, [
        { id: "retryModel", primary: true },
        { id: "fallback", primary: false },
        { id: "diagnostics", primary: false },
      ]);
    } finally {
      setLocale(prevLocale);
    }
  });

  it("formats concise paste-ready error copy text preferring raw upstream details", async () => {
    const { formatErrorCardCopyText } = await import("../components/timeline/assistant-error-card");

    // Standard upstream API error (matches NativeAgentError 400 card)
    assertEqual(
      formatErrorCardCopyText({
        title: "NativeAgentError",
        rawErrorName: "NativeAgentError",
        statusCode: 400,
        providerID: "ainode-pro",
        modelID: "gpt-6.2-sol",
        rawErrorMessage:
          "HTTP 400: Your account is not active, please check your billing details on our website.",
        message:
          "HTTP 400: Your account is not active, please check your billing details on our website.",
      }),
      "NativeAgentError (400) [ainode-pro / gpt-6.2-sol]\nHTTP 400: Your account is not active, please check your billing details on our website."
    );

    // Localized notice card (e.g. network interruption or balance) still copies raw upstream details
    assertEqual(
      formatErrorCardCopyText({
        title: "Network connection interrupted",
        rawErrorName: "RunnerError",
        statusCode: 502,
        providerID: "antigravity",
        modelID: "gemini-3-pro",
        rawErrorMessage: 'Post "https://example.com": EOF',
        rawDetails: 'Post "https://example.com": EOF',
        message: "Connection to the model service was closed or timed out.",
      }),
      'RunnerError (502) [antigravity / gemini-3-pro]\nPost "https://example.com": EOF'
    );

    // Avoids duplicating status code when already present in error name, and avoids duplicating body == header
    assertEqual(
      formatErrorCardCopyText({
        rawErrorName: "APIError (429)",
        statusCode: 429,
        message: "APIError (429)",
      }),
      "APIError (429)"
    );

    // Retry card with only model tag and message
    assertEqual(
      formatErrorCardCopyText({
        providerID: "openai",
        modelID: "gpt-5",
        message: "Rate limit exceeded",
      }),
      "[openai / gpt-5]\nRate limit exceeded"
    );

    // Empty input yields empty string (hides copy button)
    assertEqual(formatErrorCardCopyText({}), "");
  });

  it("classifies HTTP 403 subscription quota exceeded as quota failover rather than auth", () => {
    const decision = decideAutoFailover(
      {
        name: "NativeAgentError",
        data: { message: "HTTP 403: subscription quota exceeded", statusCode: 403 },
      },
      6_000
    );
    assertDeepEqual(decision, { failover: true, penalize: true, reason: "quota" });
  });
});
