// web/src/services/platform-api.ts
import { requestJSON } from "./http";

export interface AuthUserProfile {
  id: number;
  email: string;
  nickname: string;
  username?: string;
  avatar?: string;
  avatarUrl?: string;
  role?: string;
  plan?: string;
}

export interface AuthStatusSnapshot {
  isLoggedIn: boolean;
  accountRevision?: string;
  isAuthorizing: boolean;
  pendingState?: string;
  user?: AuthUserProfile;
  expiresAt?: string;
  serverBaseUrl: string;
  siteBaseUrl?: string;
  lastVerifiedAt?: string;
}

export interface StartAuthResponse {
  state: string;
  authUrl: string;
}

export type UpdateDownloadSource = "auto" | "cdn" | "global";

export interface UpdateMirrors {
  cn?: string;
  cdn?: string;
  global?: string;
}

export interface InstallUpdateOptions {
  source?: UpdateDownloadSource;
  useSelfUpdater?: boolean;
}

export interface NativeUpdateStatus {
  available: boolean;
  draining: boolean;
  managedBy?: string;
  upgradeCommand?: string;
  progress?: NativeUpdateProgress;
}

export interface CliLinkStatus {
  installed: boolean;
  current: boolean;
  external?: boolean;
  inPath: boolean;
  linkPath?: string;
  targetPath?: string;
  executable?: string;
  suggestedDir?: string;
  pathHint?: string;
  error?: string;
}

export interface NativeUpdateProgress {
  phase: "preparing" | "downloading" | "verifying" | "staging" | "restarting" | "failed";
  downloadedBytes: number;
  totalBytes: number;
  source?: string;
  error?: string;
}

export interface UpdateCheckResult {
  currentVersion: string;
  latestVersion: string;
  versionCode: number;
  needUpdate: boolean;
  title: string;
  releaseNotes: string;
  downloadUrl: string;
  mirrors: UpdateMirrors;
  mandatory: boolean;
  sha256?: string;
  checkedAt: string;
}

export interface ConnectableGatewayItem {
  id: string;
  name: string;
  domain: string;
  url: string;
  baseUrl: string;
  isSelfOperated: boolean;
  canOneClickConnect: boolean;
  badge?: string;
  badgeTone?: "positive" | "info" | "warning";
  savingsPercent: number;
  priceLabel: string;
  officialPriceCNY: number;
  latencyMs: number;
  uptime: string;
  models: string[];
  recommendedModels: string[];
  features: string[];
  caveat: string;
  authUrl?: string;
}

export interface ConnectableGatewaysResponse {
  code: number;
  message: string;
  data: {
    total: number;
    items: ConnectableGatewayItem[];
  };
}

export interface ModelPricingItem {
  slug: string;
  name: string;
  vendor: string;
  apiName?: string;
  gatewayModelName?: string;
  aaSlug?: string;
  price: {
    currency: string;
    input: number;
    output: number;
    cacheRead?: number;
    cacheWrite?: number;
  };
  contextWindow: number;
  maxOutputTokens?: number;
  modalities?: string[];
  category?: string;
  isDefault?: boolean;
  reasoning?: boolean;
  isFree?: boolean;
  updatedAt?: string;
}

export interface ModelPricingResponse {
  code: number;
  message: string;
  data: {
    updatedAt: string;
    total: number;
    items: ModelPricingItem[];
  };
}

export interface FreeTierGuideRemoteItem {
  id: string;
  providerID: string;
  name: string;
  badge: string;
  quotaLabel: string;
  steps: string[];
  signupUrl: string;
  baseUrl: string;
  customMode?: boolean;
  recommendedModels: string[];
}

export interface FreeTiersResponse {
  code: number;
  message: string;
  data: {
    updatedAt: string;
    total: number;
    items: FreeTierGuideRemoteItem[];
  };
}

export type PortalTarget =
  | "dashboard"
  | "rewards"
  | "models"
  | "keys"
  | "billing"
  | "account"
  | "feedback";

// Only a bundled extension may install the desktop account transport. Keep
// stable delegates because the provider API captures its methods at import.
export interface DesktopAccountAPI {
  getStatus(signal?: AbortSignal): Promise<AuthStatusSnapshot>;
  startAuth(): Promise<StartAuthResponse>;
  cancelAuth(): Promise<{ success: boolean }>;
  exchange(handoffToken: string, state: string): Promise<{ success: boolean; user: AuthUserProfile }>;
  logout(): Promise<{ success: boolean }>;
  openPortalPage(target: PortalTarget): Promise<{ success: boolean; url: string }>;
  models(): Promise<OfficialChannelModelsResponse>;
  connect(): Promise<OfficialChannelConnectResponse>;
}

let account: DesktopAccountAPI | undefined;

export function registerDesktopAccount(api: DesktopAccountAPI | undefined) {
  account = api;
}

export function hasDesktopAccount(): boolean {
  return account !== undefined;
}

function unavailable(): Promise<never> {
  return Promise.reject(new Error("Desktop account extension unavailable"));
}

export const authAPI = {
  getStatus(signal?: AbortSignal): Promise<AuthStatusSnapshot> {
    return account?.getStatus(signal) ?? unavailable();
  },
  startAuth(): Promise<StartAuthResponse> {
    return account?.startAuth() ?? unavailable();
  },
  cancelAuth(): Promise<{ success: boolean }> {
    return account?.cancelAuth() ?? unavailable();
  },
  exchange(
    handoffToken: string,
    state: string
  ): Promise<{ success: boolean; user: AuthUserProfile }> {
    return account?.exchange(handoffToken, state) ?? unavailable();
  },
  logout(): Promise<{ success: boolean }> {
    return account?.logout() ?? unavailable();
  },
  openPortalPage(
    target: PortalTarget
  ): Promise<{ success: boolean; url: string }> {
    return account?.openPortalPage(target) ?? unavailable();
  },
};

export const updaterAPI = {
  nativeStatus(): Promise<NativeUpdateStatus> {
    return requestJSON("/api/hoxi/updater/native");
  },
  install(options?: InstallUpdateOptions): Promise<{ started: true }> {
    const hasCustomOptions = Boolean(
      options && ((options.source && options.source !== "auto") || options.useSelfUpdater)
    );
    if (!hasCustomOptions) {
      return requestJSON("/api/hoxi/updater/install", { method: "POST" });
    }
    return requestJSON("/api/hoxi/updater/install", {
      method: "POST",
      body: JSON.stringify({
        ...(options?.source ? { source: options.source } : {}),
        ...(options?.useSelfUpdater ? { useSelfUpdater: true } : {}),
      }),
    });
  },
  checkUpdate(): Promise<UpdateCheckResult> {
    return requestJSON("/api/hoxi/updater/check");
  },
};

export const cliLinkAPI = {
  getStatus(): Promise<CliLinkStatus> {
    return requestJSON("/api/hoxi/system/cli-link");
  },
  install(): Promise<CliLinkStatus> {
    return requestJSON("/api/hoxi/system/cli-link", { method: "POST" });
  },
  uninstall(): Promise<CliLinkStatus> {
    return requestJSON("/api/hoxi/system/cli-link", { method: "DELETE" });
  },
};

export interface ModelDirectory {
  getConnectableGateways(lang?: string): Promise<ConnectableGatewayItem[]>;
  getModelPricing(forceRefresh?: boolean): Promise<ModelPricingItem[]>;
  getFreeTiers(lang?: string): Promise<FreeTierGuideRemoteItem[]>;
}

// No directory is required for BYOK. Empty lists preserve local pricing and
// suppress optional recommendations without probing the network on startup.
export let leaderboardAPI: ModelDirectory = {
  async getConnectableGateways() { return []; },
  async getModelPricing() { return []; },
  async getFreeTiers() { return []; },
};

export function registerModelDirectory(directory: ModelDirectory): void {
  leaderboardAPI = directory;
}

export interface ProviderMcpOAuthModelItem {
  id: string;
  name: string;
  category?: string;
  modality?: string;
  capabilities?: string[];
  image_translate?: {
    output_modes?: string[];
    outputModes?: string[];
  };
  inputPrice?: number;
  outputPrice?: number;
}

export interface ProviderMcpOAuthStartResponse {
  state: string;
  authUrl: string;
  siteOrigin: string;
}

export interface ProviderMcpOAuthPollResponse {
  status: "pending" | "authorized" | "expired" | "error";
  providerId?: string;
  providerName?: string;
  siteOrigin?: string;
  mcpUrl?: string;
  baseUrl?: string;
  accountLabel?: string;
  models?: ProviderMcpOAuthModelItem[];
  error?: string;
}

export const providerMcpOAuthAPI = {
  start(req: {
    providerId: string;
    providerName?: string;
    siteUrl?: string;
    baseUrl?: string;
    recommendedModels?: string[];
  }): Promise<ProviderMcpOAuthStartResponse> {
    return requestJSON("/api/hoxi/provider/mcp-oauth/start", {
      method: "POST",
      body: JSON.stringify(req),
    });
  },
  poll(state: string): Promise<ProviderMcpOAuthPollResponse> {
    return requestJSON(
      `/api/hoxi/provider/mcp-oauth/poll?state=${encodeURIComponent(state)}`
    );
  },
};

export interface OfficialChannelModel {
  id: string;
  name: string;
  vendor?: string;
  category?: string;
  modality?: string;
  capabilities?: string[];
  image_translate?: {
    output_modes?: string[];
    outputModes?: string[];
  };
  isChatModel?: boolean;
  isDefault?: boolean;
  defaultVoice?: string;
  billingMode?: string;
  inputPointsPerM: number;
  outputPointsPerM: number;
  perCallPoints: number;
}

export interface OfficialChannelModelsResponse {
  authenticated: boolean;
  gatewayAvailable: boolean;
  baseUrl: string;
  models: OfficialChannelModel[];
  categories?: Record<string, string[]>;
  defaults?: Record<string, string>;
  error?: string;
}

export interface OfficialChannelConnectResponse {
  authenticated: boolean;
  providerId: string;
  baseUrl: string;
  modelCount: number;
  models: OfficialChannelModel[];
  categories?: Record<string, string[]>;
  defaults?: Record<string, string>;
}

// officialChannelAPI resolves the models the signed-in Hoxi account may call on
// the official gateway channel via the account device token (no browser OAuth).
export const officialChannelAPI = {
  models(): Promise<OfficialChannelModelsResponse> {
    return account?.models() ?? unavailable();
  },
  connect(): Promise<OfficialChannelConnectResponse> {
    return account?.connect() ?? unavailable();
  },
};

