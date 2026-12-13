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

export interface MemberCheckinStatus {
  accountLinked?: boolean;
  userId?: number;
  email?: string;
  emailVerified?: boolean;
  gatewayAvailable?: boolean;
  date?: string;
  checkedInToday: boolean;
  alreadyCheckedIn?: boolean;
  streak: number;
  maxStreak?: number;
  todayPoints: number;
  nextPoints: number;
  todayPointsRange?: { min: number; max: number };
  nextPointsRange?: { min: number; max: number };
  balance: number;
  walletPoints?: number;
  pendingPoints?: number;
  totalDays?: number;
  rewardStatus?: string;
  rewardOperationId?: string | null;
  rewardError?: string | null;
  rewardCapReason?: string | null;
  monthlyCapReached?: boolean;
  rewardPartiallyCapped?: boolean;
  rule?: {
    version?: string;
    randomEnabled?: boolean;
    randomMinPoints?: number;
    randomMaxPoints?: number;
    basePoints: number;
    streakStep: number;
    maxPoints: number;
  };
  milestones?: Array<{ day: number; points: number }>;
  nextMilestone?: { day: number; points: number; daysLeft: number } | null;
}

export type PortalTarget =
  | "dashboard"
  | "rewards"
  | "models"
  | "keys"
  | "billing"
  | "account"
  | "feedback";

export const authAPI = {
  getStatus(): Promise<AuthStatusSnapshot> {
    return requestJSON("/api/hoxi/auth/status");
  },
  startAuth(): Promise<StartAuthResponse> {
    return requestJSON("/api/hoxi/auth/start", { method: "POST" });
  },
  cancelAuth(): Promise<{ success: boolean }> {
    return requestJSON("/api/hoxi/auth/cancel", { method: "POST" });
  },
  exchange(
    handoffToken: string,
    state: string
  ): Promise<{ success: boolean; user: AuthUserProfile }> {
    return requestJSON("/api/hoxi/auth/exchange", {
      method: "POST",
      body: JSON.stringify({ handoffToken, state }),
    });
  },
  logout(): Promise<{ success: boolean }> {
    return requestJSON("/api/hoxi/auth/logout", { method: "POST" });
  },
  getMemberStatus(): Promise<MemberCheckinStatus> {
    return requestJSON("/api/hoxi/auth/member");
  },
  checkin(): Promise<MemberCheckinStatus> {
    return requestJSON("/api/hoxi/auth/checkin", {
      method: "POST",
      body: JSON.stringify({}),
    });
  },
  openPortalPage(
    target: PortalTarget
  ): Promise<{ success: boolean; url: string }> {
    return requestJSON("/api/hoxi/auth/open-url", {
      method: "POST",
      body: JSON.stringify({ target }),
    });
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

export const leaderboardAPI = {
  async getConnectableGateways(
    lang: string = "en"
  ): Promise<ConnectableGatewayItem[]> {
    const json = await requestJSON<ConnectableGatewaysResponse>(
      `/api/hoxi/gateways/connectable?lang=${encodeURIComponent(lang)}`
    );
    return json.data?.items || [];
  },
  async getModelPricing(
    forceRefresh: boolean = false
  ): Promise<ModelPricingItem[]> {
    const q = forceRefresh ? "?refresh=1" : "";
    const json = await requestJSON<ModelPricingResponse>(
      `/api/hoxi/models/pricing${q}`
    );
    return json.data?.items || [];
  },
  async getFreeTiers(
    lang: string = "en"
  ): Promise<FreeTierGuideRemoteItem[]> {
    const json = await requestJSON<FreeTiersResponse>(
      `/api/hoxi/models/free-tiers?lang=${encodeURIComponent(lang)}`
    );
    return json.data?.items || [];
  },
};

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
    return requestJSON("/api/hoxi/provider/official/models");
  },
  connect(): Promise<OfficialChannelConnectResponse> {
    return requestJSON("/api/hoxi/provider/official/connect", {
      method: "POST",
      body: JSON.stringify({}),
    });
  },
};

