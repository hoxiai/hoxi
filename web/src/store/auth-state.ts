// web/src/store/auth-state.ts
import { batch } from "solid-js";
import { createStore } from "solid-js/store";
import { t } from "../i18n";
import { authAPI, type AuthStatusSnapshot, type AuthUserProfile } from "../services/api";
import { openExternalBrowserURL } from "../services/desktop-events";
import { errorMessageOf } from "../services/http";
import { hasDesktopAccount, type PortalTarget } from "../services/platform-api";

export { hasDesktopAccount };

// An optional account extension owns its data, refresh policy and UI. A missing
// balance means unknown, not zero. Install once before mounting the application.
export interface AccountBenefits {
  readonly balance: number | null;
  readonly claimLabel: string;
  readonly canClaim: boolean;
  readonly claiming: boolean;
  readonly error: string | null;
  claim(): Promise<boolean>;
  openTopUp(): void;
  refresh(minIntervalMs?: number): Promise<void>;
  afterTurn(sessionID: string): void;
  start(): () => void;
  reset(): void;
}

export let accountBenefits: AccountBenefits | undefined;

export function registerAccountBenefits(benefits: AccountBenefits | undefined): void {
  accountBenefits = benefits;
}

export interface DesktopAuthState {
  isLoggedIn: boolean;
  accountRevision: string;
  isAuthorizing: boolean;
  user: AuthUserProfile | null;
  expiresAt: string | null;
  serverBaseUrl: string;
  siteBaseUrl: string;
  lastCheckedAt: string | null;
  error: string | null;
}

export const [desktopAuth, setDesktopAuth] = createStore<DesktopAuthState>({
  isLoggedIn: false,
  accountRevision: "",
  isAuthorizing: false,
  user: null,
  expiresAt: null,
  serverBaseUrl: "https://hoxi.ai",
  siteBaseUrl: "",
  lastCheckedAt: null,
  error: null,
});

let pollTimer: ReturnType<typeof setInterval> | null = null;
let authGeneration = 0;
let authFlowSeq = 0;
let startingAuth = false;

function stopPolling() {
  if (pollTimer) {
    clearInterval(pollTimer);
    pollTimer = null;
  }
}

const authChangeListeners = new Set<() => void>();

export function onDesktopAuthChanged(fn: () => void): () => void {
  authChangeListeners.add(fn);
  return () => authChangeListeners.delete(fn);
}

export function desktopAuthGeneration(): number {
  return authGeneration;
}

function notifyAccountChanged(): void {
  for (const fn of authChangeListeners) fn();
}

export function formatMemberPoints(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return "0";
  return value.toLocaleString(undefined, {
    minimumFractionDigits: 0,
    maximumFractionDigits: 2,
  });
}

export function desktopUserDisplayName(): string {
  return (desktopAuth.user?.nickname || desktopAuth.user?.username || "Developer").trim();
}

export function desktopUserEmail(): string {
  return desktopAuth.user?.email || "";
}

export function desktopUserAvatar(): string {
  return desktopAuth.user?.avatar || desktopAuth.user?.avatarUrl || "";
}

export function desktopUserPlan(): string {
  return desktopAuth.user?.plan || t("settings.accountPlanBadge");
}

export function desktopUserInitial(): string {
  const name = desktopUserDisplayName();
  return name ? name.charAt(0).toUpperCase() : "U";
}

export function invalidateDesktopAuth(generation: number): void {
  if (generation === authGeneration) resetLoggedOutState();
}

function resetLoggedOutState() {
  stopPolling();
  authGeneration++;
  batch(() => {
    accountBenefits?.reset();
    setDesktopAuth({
      isLoggedIn: false,
      accountRevision: "",
      isAuthorizing: false,
      user: null,
      expiresAt: null,
      error: null,
    });
    notifyAccountChanged();
  });
}

const OFFICIAL_SERVER_ORIGINS = new Set([
  "https://hoxi.ai",
  "https://www.hoxi.ai",
  "https://hoxi.work",
  "https://www.hoxi.work",
]);

function normalizeOrigin(raw: string): string {
  return raw.trim().replace(/\/+$/, "");
}

export function isOfficialAuthServer(baseUrl: string): boolean {
  const normalized = normalizeOrigin(baseUrl).toLowerCase();
  return OFFICIAL_SERVER_ORIGINS.has(normalized);
}

export function isCustomAuthServer(baseUrl: string): boolean {
  const normalized = normalizeOrigin(baseUrl);
  return normalized !== "" && !isOfficialAuthServer(normalized);
}

export function resolveOfficialWebURL(path: string): string {
  const base = normalizeOrigin(desktopAuth.siteBaseUrl || desktopAuth.serverBaseUrl || "https://hoxi.ai");
  const cleanPath = path.startsWith("/") ? path : `/${path}`;
  return `${base}${cleanPath}`;
}

export function resolveOfficialAuthURL(path: string): string {
  const base = normalizeOrigin(desktopAuth.serverBaseUrl || desktopAuth.siteBaseUrl || "https://hoxi.ai");
  const cleanPath = path.startsWith("/") ? path : `/${path}`;
  return `${base}${cleanPath}`;
}

export function resolveOfficialHostLabel(): string {
  const base = normalizeOrigin(desktopAuth.siteBaseUrl || desktopAuth.serverBaseUrl || "https://hoxi.ai");
  try {
    return new URL(base).host || "hoxi.ai";
  } catch {
    return "hoxi.ai";
  }
}

export function resolveOfficialMcpURL(): string {
  return resolveOfficialAuthURL("/api/mcp");
}

export function resolveOfficialGatewayBaseURL(): string {
  const base = normalizeOrigin(desktopAuth.serverBaseUrl || desktopAuth.siteBaseUrl || "https://hoxi.ai");
  try {
    const parsed = new URL(base);
    const host = parsed.hostname.toLowerCase();
    if (!host) return "https://api.hoxi.ai/v1";
    if (host === "127.0.0.1" || host === "localhost" || host === "::1" || host === "[::1]") {
      return `${parsed.origin}/v1`;
    }
    const bareHost = host.startsWith("www.") ? host.slice(4) : host;
    const apiHost = bareHost.startsWith("api.") ? bareHost : `api.${bareHost}`;
    return `${parsed.protocol}//${apiHost}/v1`;
  } catch {
    return "https://api.hoxi.ai/v1";
  }
}

export async function openDesktopPortalPage(target: PortalTarget): Promise<void> {
  if (!hasDesktopAccount()) return;
  try {
    await authAPI.openPortalPage(target);
  } catch {
    const fallbackUrl =
      target === "feedback"
        ? "https://github.com/hoxiai/hoxi/issues"
        : resolveOfficialAuthURL(`/user/${target}`);
    openExternalBrowserURL(fallbackUrl);
  }
}

export async function refreshAuthStatus(options?: { signal?: AbortSignal; skipBenefits?: boolean }): Promise<AuthStatusSnapshot | null> {
  const generation = authGeneration;
  const flowSeq = authFlowSeq;
  const revision = desktopAuth.accountRevision;
  try {
    const snap = await authAPI.getStatus(options?.signal);
    if (options?.signal?.aborted || generation !== authGeneration || flowSeq !== authFlowSeq || revision !== desktopAuth.accountRevision) return null;
    const nextRevision = snap.accountRevision ?? "";
    const wasLoggedIn = desktopAuth.isLoggedIn;
    const changed =
      wasLoggedIn !== snap.isLoggedIn ||
      revision !== nextRevision ||
      desktopAuth.user?.id !== snap.user?.id ||
      desktopAuth.serverBaseUrl !== snap.serverBaseUrl;
    const loggedOut = !snap.isLoggedIn && !snap.isAuthorizing;
    // Effects must never see an old identity paired with a new balance or vice versa.
    batch(() => {
      if (changed) authGeneration++;
      if (changed || loggedOut) accountBenefits?.reset();
      setDesktopAuth({
        isLoggedIn: snap.isLoggedIn,
        accountRevision: nextRevision,
        isAuthorizing: snap.isAuthorizing,
        user: snap.user || null,
        expiresAt: snap.expiresAt || null,
        serverBaseUrl: snap.serverBaseUrl,
        siteBaseUrl: snap.siteBaseUrl || "",
        lastCheckedAt: new Date().toISOString(),
        error: null,
      });
      if ((wasLoggedIn && changed) || loggedOut) notifyAccountChanged();
    });

    if (snap.isLoggedIn && snap.user) {
      stopPolling();
      if (!options?.skipBenefits) void accountBenefits?.refresh();
    } else if (loggedOut) {
      stopPolling();
    }

    return snap;
  } catch {
    // Passive background status sync should not pop up an unprompted login error alert.
    return null;
  }
}

export function clearDesktopAuthError(): void {
  setDesktopAuth("error", null);
}

export async function startDesktopAuthorization(): Promise<string | null> {
  if (startingAuth) return null;
  startingAuth = true;
  const seq = ++authFlowSeq;
  try {
    setDesktopAuth({ isAuthorizing: true, error: null });
    const res = await authAPI.startAuth();
    if (seq !== authFlowSeq) {
      void authAPI.cancelAuth().catch(() => {});
      return null;
    }

    stopPolling();
    // 开启前端每 1.5 秒轻量同步状态
    let checking = false;
    pollTimer = setInterval(async () => {
      if (checking || seq !== authFlowSeq) return;
      checking = true;
      try {
        await refreshAuthStatus();
      } finally {
        checking = false;
      }
    }, 1500);

    return res.authUrl;
  } catch (err: any) {
    if (seq === authFlowSeq) {
      setDesktopAuth({
        isAuthorizing: false,
        error: errorMessageOf(err, "Failed to start authorization"),
      });
    }
    return null;
  } finally {
    startingAuth = false;
  }
}

export async function cancelDesktopAuthorization(): Promise<void> {
  authFlowSeq++;
  stopPolling();
  setDesktopAuth({ isAuthorizing: false, error: null });
  try {
    await authAPI.cancelAuth();
  } catch {
    // Pending backend attempt still expires on its own if cancel fails.
  }
}

export async function logoutDesktopAccount(): Promise<void> {
  stopPolling();
  try {
    const result = await authAPI.logout();
    if (!result.success) throw new Error("Logout was not confirmed");
  } catch (err) {
    // The device token may already be gone while dependent credential cleanup failed.
    await refreshAuthStatus();
    setDesktopAuth("error", errorMessageOf(err, "Logout failed"));
    throw err;
  }
  resetLoggedOutState();
}
