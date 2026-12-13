import { authAPI, hoxiAPI } from "../services/api";
import { errorMessageOf } from "../services/http";
import { hasDesktopAccount, officialChannelAPI } from "../services/platform-api";
import { appSettings, openSettingsModal, requestSettingsTab, setAppSettings } from "../store/settings";
import {
  accountBenefits,
  cancelDesktopAuthorization,
  clearDesktopAuthError,
  desktopAuth,
  desktopAuthGeneration,
  desktopUserDisplayName,
  desktopUserInitial,
  desktopUserPlan,
  formatMemberPoints,
  invalidateDesktopAuth,
  isCustomAuthServer,
  isOfficialAuthServer,
  logoutDesktopAccount,
  refreshAuthStatus,
  resolveOfficialAuthURL,
  resolveOfficialGatewayBaseURL,
  resolveOfficialHostLabel,
  resolveOfficialMcpURL,
  resolveOfficialWebURL,
  setDesktopAuth,
  startDesktopAuthorization,
} from "../store/auth-state";
import { connectOfficialChannel, officialChannelState, setOfficialChannelState } from "../store/provider-official";
import { OFFICIAL_PROVIDER_ID, setWorkspace, workspace } from "../store/workspace-state";
import { assertEqual, describe, it } from "./test-harness";

describe("desktop auth state & race protection", () => {
  it("makes no account or hosted model requests and redirects stale tabs without an extension", async () => {
    const previousFetch = globalThis.fetch;
    const previous = { activeTab: appSettings.activeTab, modalOpen: appSettings.modalOpen };
    const editing = workspace.editingProviderID;
    let calls = 0;
    try {
      assertEqual(accountBenefits, undefined);
      assertEqual(hasDesktopAccount(), false);
      globalThis.fetch = async () => { calls++; throw new Error("unexpected network request"); };
      assertEqual(await refreshAuthStatus(), null);
      const results = await Promise.allSettled([officialChannelAPI.models(), officialChannelAPI.connect()]);
      assertEqual(results.every((r) => r.status === "rejected"), true);
      openSettingsModal("account");
      assertEqual(appSettings.activeTab, "general");
      requestSettingsTab("official");
      assertEqual(appSettings.activeTab, "providers");
      assertEqual(calls, 0);
    } finally {
      globalThis.fetch = previousFetch;
      setAppSettings(previous);
      setWorkspace("editingProviderID", editing);
    }
  });

  it("invalidates only the matching account generation", async () => {
    const previousStatus = authAPI.getStatus;
    try {
      setDesktopAuth({ isLoggedIn: false, user: null });
      const previousGeneration = desktopAuthGeneration();
      authAPI.getStatus = async () => ({
        isLoggedIn: true, isAuthorizing: false, serverBaseUrl: "https://hoxi.ai",
        user: { id: 1, email: "dev@hoxi.ai", nickname: "Dev" },
      });
      await refreshAuthStatus();
      invalidateDesktopAuth(previousGeneration);
      assertEqual(desktopAuth.isLoggedIn, true);
      invalidateDesktopAuth(desktopAuthGeneration());
      assertEqual(desktopAuth.isLoggedIn, false);
      assertEqual(desktopAuth.user, null);
    } finally {
      authAPI.getStatus = previousStatus;
    }
  });

  it("resyncs revoked provisioning once and ignores a late 401 after same-user reauthorization", async () => {
    const saved = { auth: { ...desktopAuth }, get: authAPI.getStatus, connect: hoxiAPI.connectOfficialChannelProvider };
    const user = { id: 1, email: "dev@hoxi.ai", nickname: "Dev" };
    const serverBaseUrl = "https://hoxi.ai";
    let calls = 0;
    let reads = 0;
    try {
      setDesktopAuth({ isLoggedIn: true, user, serverBaseUrl, accountRevision: "first" });
      authAPI.getStatus = async () => {
        reads++;
        return reads === 1
          ? { isLoggedIn: true, user, isAuthorizing: false, serverBaseUrl, accountRevision: "second" }
          : { isLoggedIn: false, isAuthorizing: false, serverBaseUrl };
      };
      hoxiAPI.connectOfficialChannelProvider = async () => {
        if (++calls === 1) await refreshAuthStatus();
        throw new Error("HTTP 401: not logged in");
      };
      await connectOfficialChannel().catch(() => {});
      assertEqual(desktopAuth.accountRevision, "second");
      assertEqual(reads, 1);
      await connectOfficialChannel().catch(() => {});
      assertEqual(reads, 2);
      assertEqual(calls, 2);
      assertEqual(desktopAuth.isLoggedIn, false);
    } finally {
      setDesktopAuth(saved.auth);
      authAPI.getStatus = saved.get;
      hoxiAPI.connectOfficialChannelProvider = saved.connect;
    }
  });

  it("purges hoxi-official provider state and catalog on logout", async () => {
    const origLogout = authAPI.logout;
    const prevHoxiProviders = workspace.hoxiProviders;
    const prevConnected = workspace.connectedProviders;
    const prevProviders = workspace.providers;
    const prevDefaultModel = workspace.defaultAI.model;
    try {
      authAPI.logout = async () => ({ success: true });
      setDesktopAuth({
        isLoggedIn: true,
        user: { id: 1, email: "dev@hoxi.ai", nickname: "Dev" },
      });
      setOfficialChannelState({
        loaded: true,
        loading: false,
        baseUrl: "https://api.hoxi.ai/v1",
        models: [{ id: "gpt-5.4", name: "GPT-5.4", inputPointsPerM: 25000, outputPointsPerM: 100000, perCallPoints: 0 }],
        error: null,
      });
      setWorkspace({
        globalConfig: { provider: { [OFFICIAL_PROVIDER_ID]: { models: { "gpt-5.4": {} } } } },
        hoxiProviders: {
          [OFFICIAL_PROVIDER_ID]: { name: "Hoxi Official", models: { "gpt-5.4": { name: "GPT-5.4" } } },
          anthropic: { name: "Anthropic", models: { "claude-sonnet-4-6": { name: "Claude Sonnet 4.6" } } },
        },
        connectedProviders: [OFFICIAL_PROVIDER_ID, "anthropic"],
        providers: [
          { id: OFFICIAL_PROVIDER_ID, name: "Hoxi Official", models: { "gpt-5.4": { id: "gpt-5.4", name: "GPT-5.4" } } },
          { id: "anthropic", name: "Anthropic", models: { "claude-sonnet-4-6": { id: "claude-sonnet-4-6", name: "Claude Sonnet 4.6" } } },
        ],
      });
      setWorkspace("defaultAI", "model", { providerID: OFFICIAL_PROVIDER_ID, modelID: "gpt-5.4" });

      await logoutDesktopAccount();

      assertEqual(desktopAuth.isLoggedIn, false);
      assertEqual(officialChannelState.loaded, false);
      assertEqual(officialChannelState.models.length, 0);
      assertEqual(Boolean(workspace.hoxiProviders[OFFICIAL_PROVIDER_ID]), false);
      assertEqual(Boolean(workspace.globalConfig?.provider?.[OFFICIAL_PROVIDER_ID]), false);
      assertEqual(workspace.connectedProviders.includes(OFFICIAL_PROVIDER_ID), false);
      assertEqual(workspace.providers.some((p) => p.id === OFFICIAL_PROVIDER_ID), false);
      assertEqual(workspace.selectedModel, null);
    } finally {
      authAPI.logout = origLogout;
      setWorkspace({
        hoxiProviders: prevHoxiProviders,
        connectedProviders: prevConnected,
        providers: prevProviders,
      });
      setWorkspace("defaultAI", "model", prevDefaultModel);
    }
  });

  it("formats member points and user identity selectors consistently", () => {
    assertEqual(formatMemberPoints(1200), "1,200");
    assertEqual(formatMemberPoints(12.5), "12.5");
    assertEqual(formatMemberPoints(12.567), "12.57");
    setDesktopAuth({
      isLoggedIn: true,
      user: { id: 1, email: "alice@hoxi.ai", nickname: "Alice", plan: "Pro" },
    });
    assertEqual(desktopUserDisplayName(), "Alice");
    assertEqual(desktopUserPlan(), "Pro");
    assertEqual(desktopUserInitial(), "A");
  });
});


describe("logout model and credential cleanup", () => {
  it("clears official session models without selecting an unconnected provider", async () => {
    const origLogout = authAPI.logout;
    const saved = { providers: workspace.providers, connectedProviders: workspace.connectedProviders, model: workspace.defaultAI.model };
    const sid = "ses_logout_regression";
    try {
      authAPI.logout = async () => ({ success: true });
      setDesktopAuth({ isLoggedIn: true });
      setWorkspace({ providers: [{ id: "opencode", name: "OpenCode", models: { free: { id: "free", name: "Free" } } }], connectedProviders: [OFFICIAL_PROVIDER_ID] });
      setWorkspace("defaultAI", "model", { providerID: OFFICIAL_PROVIDER_ID, modelID: "old" });
      setWorkspace("aiBySession", sid, { ...workspace.defaultAI });
      setWorkspace("statusBySession", sid, { type: "busy" });
      await logoutDesktopAccount();
      assertEqual(workspace.defaultAI.model, null);
      assertEqual(workspace.aiBySession[sid]?.model, null);
      assertEqual(workspace.connectedProviders.length, 0);
    } finally {
      authAPI.logout = origLogout;
      setWorkspace("providers", saved.providers);
      setWorkspace("connectedProviders", saved.connectedProviders);
      setWorkspace("defaultAI", "model", saved.model);
      setWorkspace("aiBySession", sid, undefined as any);
      setWorkspace("statusBySession", sid, undefined as any);
    }
  });

  it("shows cleanup errors while synchronizing an already-cleared device login", async () => {
    const origLogout = authAPI.logout;
    const origStatus = authAPI.getStatus;
    try {
      setDesktopAuth({ isLoggedIn: true });
      authAPI.logout = async () => { throw new Error("provider cleanup failed"); };
      authAPI.getStatus = async () => ({ isLoggedIn: false, isAuthorizing: false, serverBaseUrl: "https://hoxi.ai" });
      let failed = false;
      try { await logoutDesktopAccount(); } catch { failed = true; }
      assertEqual(failed, true);
      assertEqual(desktopAuth.isLoggedIn, false);
      assertEqual(desktopAuth.error, "provider cleanup failed");
    } finally {
      authAPI.logout = origLogout;
      authAPI.getStatus = origStatus;
    }
  });
});

describe("readable server error text", () => {
  it("shows the server's message instead of the raw JSON body", () => {
    const zh = "\u8bf7\u5148\u5b8c\u6210\u90ae\u7bb1\u9a8c\u8bc1";
    assertEqual(errorMessageOf(new Error(`HTTP 403: {"error":"${zh}"}`), "x"), zh);
    assertEqual(errorMessageOf(new Error('HTTP 400: {"msg":"bad input"}'), "x"), "bad input");
    assertEqual(errorMessageOf(new Error('HTTP 400: {"message":"nope"}'), "x"), "nope");
    assertEqual(errorMessageOf(new Error('HTTP 502: {"error":{"message":"upstream down"}}'), "x"), "upstream down");
    assertEqual(errorMessageOf('Error: HTTP 409: {"error":"conflict"}', "x"), "conflict");
    assertEqual(errorMessageOf({ message: 'HTTP 409: {"error":"object conflict"}' }, "x"), "object conflict");
  });

  it("falls back for empty, unknown-shape or HTML bodies and keeps other errors", () => {
    assertEqual(errorMessageOf(new Error("HTTP 500: "), "fallback"), "fallback");
    assertEqual(errorMessageOf(new Error('HTTP 500: {"code":7}'), "fallback"), "fallback");
    assertEqual(errorMessageOf(new Error("HTTP 502: <html>bad gateway</html>"), "fallback"), "fallback");
    assertEqual(errorMessageOf(new Error("HTTP 503: service unavailable"), "fallback"), "service unavailable");
    assertEqual(errorMessageOf(new Error("Failed to fetch"), "fallback"), "Failed to fetch");
    assertEqual(errorMessageOf(null, "fallback"), "fallback");
  });

});

describe("desktop authorization start and cancel flow", () => {
  it("cancels backend pending state and ignores stale authorizing poll snapshots", async () => {
    const origStart = authAPI.startAuth;
    const origCancel = authAPI.cancelAuth;
    const origStatus = authAPI.getStatus;
    let cancelCalls = 0;
    try {
      setDesktopAuth({ isLoggedIn: false, isAuthorizing: false, error: "old error" });
      authAPI.startAuth = async () => ({
        state: "state-1",
        authUrl: "https://hoxi.ai/auth/authorize-desktop?state=state-1",
      });
      authAPI.cancelAuth = async () => {
        cancelCalls++;
        return { success: true };
      };
      let resolveStaleStatus!: (v: any) => void;
      authAPI.getStatus = () =>
        new Promise((resolve) => {
          resolveStaleStatus = resolve;
        });

      const url = await startDesktopAuthorization();
      assertEqual(url, "https://hoxi.ai/auth/authorize-desktop?state=state-1");
      assertEqual(desktopAuth.isAuthorizing, true);
      assertEqual(desktopAuth.error, null);

      const staleRefresh = refreshAuthStatus();
      await cancelDesktopAuthorization();
      assertEqual(cancelCalls, 1);
      assertEqual(desktopAuth.isAuthorizing, false);

      // Even if an earlier /status response resolves later with isAuthorizing: true, cancel stays honored.
      resolveStaleStatus({
        isLoggedIn: false,
        isAuthorizing: true,
        serverBaseUrl: "https://hoxi.ai",
      });
      await staleRefresh;
      assertEqual(desktopAuth.isAuthorizing, false);
    } finally {
      authAPI.startAuth = origStart;
      authAPI.cancelAuth = origCancel;
      authAPI.getStatus = origStatus;
    }
  });

  it("keeps polling after a transient failure and ignores an earlier flow's late status", async () => {
    const { startAuth, cancelAuth, getStatus } = authAPI;
    const originalInterval = globalThis.setInterval;
    const originalClear = globalThis.clearInterval;
    const timers = new Map<number, () => Promise<void>>();
    let nextID = 0;
    globalThis.setInterval = ((tick: () => Promise<void>) => {
      timers.set(++nextID, tick);
      return nextID;
    }) as typeof setInterval;
    globalThis.clearInterval = ((id: number) => { timers.delete(id); }) as typeof clearInterval;
    try {
      authAPI.startAuth = async () => ({ state: "test", authUrl: "about:blank" });
      authAPI.cancelAuth = async () => ({ success: true });
      authAPI.getStatus = async () => { throw new Error("offline"); };
      await startDesktopAuthorization();
      await timers.get(nextID)!();
      assertEqual(timers.size, 1);
      assertEqual(desktopAuth.isAuthorizing, true);

      type Status = Awaited<ReturnType<typeof getStatus>>;
      let finish!: (status: Status) => void;
      authAPI.getStatus = () => new Promise((resolve) => { finish = resolve; });
      const previous = timers.get(nextID)!();
      await cancelDesktopAuthorization();
      await startDesktopAuthorization();
      const terminal: Status = { isLoggedIn: false, isAuthorizing: false, serverBaseUrl: "https://hoxi.ai" };
      finish(terminal);
      await previous;
      assertEqual(timers.size, 1);
      assertEqual(desktopAuth.isAuthorizing, true);
      authAPI.getStatus = async () => terminal;
      await timers.get(nextID)!();
      assertEqual(timers.size, 0);
      assertEqual(desktopAuth.isAuthorizing, false);
    } finally {
      await cancelDesktopAuthorization();
      Object.assign(authAPI, { startAuth, cancelAuth, getStatus });
      globalThis.setInterval = originalInterval;
      globalThis.clearInterval = originalClear;
    }
  });

  it("cancels backend if user cancels while startAuth is still in flight", async () => {
    const origStart = authAPI.startAuth;
    const origCancel = authAPI.cancelAuth;
    let cancelCalls = 0;
    let resolveStart!: (v: any) => void;
    try {
      setDesktopAuth({ isLoggedIn: false, isAuthorizing: false, error: null });
      authAPI.startAuth = () =>
        new Promise((resolve) => {
          resolveStart = resolve;
        });
      authAPI.cancelAuth = async () => {
        cancelCalls++;
        return { success: true };
      };

      const startPromise = startDesktopAuthorization();
      assertEqual(desktopAuth.isAuthorizing, true);

      await cancelDesktopAuthorization();
      assertEqual(desktopAuth.isAuthorizing, false);
      assertEqual(cancelCalls, 1);

      resolveStart({ state: "late", authUrl: "https://hoxi.ai/auth/authorize-desktop?state=late" });
      const url = await startPromise;
      assertEqual(url, null);
      assertEqual(desktopAuth.isAuthorizing, false);
      assertEqual(cancelCalls, 2);
    } finally {
      authAPI.startAuth = origStart;
      authAPI.cancelAuth = origCancel;
    }
  });

  it("stores and clears startAuth failures", async () => {
    const origStart = authAPI.startAuth;
    try {
      setDesktopAuth({ isLoggedIn: false, isAuthorizing: false, error: null });
      authAPI.startAuth = async () => {
        throw new Error('HTTP 503: {"error":"offline mode enabled"}');
      };

      const url = await startDesktopAuthorization();
      assertEqual(url, null);
      assertEqual(desktopAuth.isAuthorizing, false);
      assertEqual(desktopAuth.error, "offline mode enabled");

      clearDesktopAuthError();
      assertEqual(desktopAuth.error, null);
    } finally {
      authAPI.startAuth = origStart;
    }
  });

  it("does not surface passive refreshAuthStatus failures as user-facing auth errors", async () => {
    const origStatus = authAPI.getStatus;
    try {
      setDesktopAuth({ isLoggedIn: false, isAuthorizing: false, error: null });
      authAPI.getStatus = async () => {
        throw new Error("Failed to fetch");
      };

      const snap = await refreshAuthStatus();
      assertEqual(snap, null);
      assertEqual(desktopAuth.error, null);
    } finally {
      authAPI.getStatus = origStatus;
    }
  });
});

describe("official domain helpers (hoxi.ai & hoxi.work)", () => {
  it("recognizes both hoxi.ai and hoxi.work as official auth servers", () => {
    for (const url of [
      "https://hoxi.ai",
      "https://www.hoxi.ai/",
      "https://hoxi.work",
      "https://www.hoxi.work/",
    ]) {
      assertEqual(isOfficialAuthServer(url), true);
      assertEqual(isCustomAuthServer(url), false);
    }
    for (const custom of [
      "http://127.0.0.1:5400",
      "http://hoxi.work",
      "https://hoxi.work.evil.com",
      "https://custom.example",
    ]) {
      assertEqual(isOfficialAuthServer(custom), false);
      assertEqual(isCustomAuthServer(custom), true);
    }
    assertEqual(isCustomAuthServer(""), false);
  });

  it("derives site, auth, MCP, and gateway URLs for unified and split hoxi.work deployments", () => {
    const prevServer = desktopAuth.serverBaseUrl;
    const prevSite = desktopAuth.siteBaseUrl;
    try {
      setDesktopAuth({ serverBaseUrl: "https://hoxi.work", siteBaseUrl: "" });
      assertEqual(resolveOfficialHostLabel(), "hoxi.work");
      assertEqual(resolveOfficialWebURL("/legal/privacy-zh.html"), "https://hoxi.work/legal/privacy-zh.html");
      assertEqual(resolveOfficialAuthURL("/user/billing"), "https://hoxi.work/user/billing");
      assertEqual(resolveOfficialMcpURL(), "https://hoxi.work/api/mcp");
      assertEqual(resolveOfficialGatewayBaseURL(), "https://api.hoxi.work/v1");

      // Split mode: Chinese site on hoxi.work while unified auth runs on hoxi.ai.
      setDesktopAuth({ serverBaseUrl: "https://hoxi.ai", siteBaseUrl: "https://hoxi.work" });
      assertEqual(resolveOfficialHostLabel(), "hoxi.work");
      assertEqual(resolveOfficialWebURL("/legal/terms-zh.html"), "https://hoxi.work/legal/terms-zh.html");
      assertEqual(resolveOfficialAuthURL("/user/account"), "https://hoxi.ai/user/account");
      assertEqual(resolveOfficialMcpURL(), "https://hoxi.ai/api/mcp");
      assertEqual(resolveOfficialGatewayBaseURL(), "https://api.hoxi.ai/v1");

      // Local IPv4 / IPv6 loopback dev servers keep origin + /v1.
      setDesktopAuth({ serverBaseUrl: "http://127.0.0.1:5400", siteBaseUrl: "" });
      assertEqual(resolveOfficialGatewayBaseURL(), "http://127.0.0.1:5400/v1");
      setDesktopAuth({ serverBaseUrl: "http://[::1]:5400", siteBaseUrl: "" });
      assertEqual(resolveOfficialGatewayBaseURL(), "http://[::1]:5400/v1");
    } finally {
      setDesktopAuth({ serverBaseUrl: prevServer, siteBaseUrl: prevSite });
    }
  });
});
