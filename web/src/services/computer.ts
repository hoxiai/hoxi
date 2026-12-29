import { requestJSON } from "./http";

export type ComputerPermissionAction = "screen" | "accessibility" | "reset" | "reveal";
export type ComputerExecutionMode = "auto" | "background" | "foreground";
export type ComputerDispatchTier = "semantic" | "background" | "foreground";
export interface ComputerScope { sessionID: string; directory: string }
export interface ComputerPermissions {
  supported: boolean;
  platform: string;
  accessibility: boolean;
  screenRecording: boolean;
  foregroundOnly: boolean;
  semanticSupported?: boolean;
  backgroundInput?: boolean;
  backgroundOnly?: boolean;
  killSwitchArmed?: boolean;
  groundingEnabled?: boolean;
  groundingProviderID?: string;
  groundingModelID?: string;
  appName?: string;
  bundleID?: string;
  appPath?: string;
}
export interface ComputerGroundingConfig {
  enabled: boolean;
  providerID?: string;
  modelID?: string;
  baseURL?: string;
  npm?: string;
  refine: boolean;
}
export interface ComputerVirtualDesktopInfo {
  available: boolean;
  runtime?: string;
  image: string;
  imageReady: boolean;
  active: boolean;
  containerID?: string;
  width?: number;
  height?: number;
  workspaceMounted?: boolean;
  workspaceReadOnly?: boolean;
  networkDisabled?: boolean;
}
export interface ComputerVirtualDesktopStartOptions {
  image?: string;
  width?: number;
  height?: number;
  mountWorkspace?: boolean;
  workspaceReadOnly?: boolean;
  allowNetwork?: boolean;
  autoApprove?: boolean;
}
export interface ComputerApp { id: string; pid: number; name: string; bundleID: string; path: string; started: string; blocked: boolean; badge?: string }
export interface ComputerGrant {
  app: ComputerApp;
  scope: ComputerScope;
  controlID?: string;
  projectID?: string;
  projectName?: string;
  sessionTitle?: string;
  primary?: boolean;
  paused: boolean;
  active: boolean;
  virtualDesktop?: boolean;
  autoApprove?: boolean;
  executionMode?: ComputerExecutionMode;
  yieldToUser?: boolean;
  lastAction?: string;
  lastActionAt?: number;
  lastDispatchTier?: ComputerDispatchTier;
  blockedAction?: string;
  inFlight?: boolean;
  inFlightAction?: string;
  yieldingToUser?: boolean;
  killSwitchArmed?: boolean;
}
export interface ComputerRect { x: number; y: number; width: number; height: number }
export interface ComputerWindow { id: string; title: string; bounds: ComputerRect }
export interface ComputerElement { id: number; windowID: string; role: string; name: string; value?: string; secure?: boolean; focused?: boolean; disabled?: boolean; bounds: ComputerRect; windowBounds?: ComputerRect }
export interface ComputerSnapshot { app: ComputerApp; windows: ComputerWindow[]; elements: ComputerElement[]; elementsComplete: boolean; windowID: string; observationID: string; image?: string; width: number; height: number }

export function computerURL(endpoint: string, scope?: ComputerScope): string {
  const query = scope ? `?${new URLSearchParams({ sessionID: scope.sessionID, directory: scope.directory })}` : "";
  return `/api/hoxi/computer/${endpoint}${query}`;
}
async function request<T>(
  endpoint: string,
  signal: AbortSignal,
  scope?: ComputerScope,
  body?: object,
  methodOverride?: "GET" | "POST" | "PUT"
): Promise<T> {
  return requestJSON<T>(computerURL(endpoint, scope), {
    method: methodOverride ?? (body ? "POST" : "GET"),
    cache: "no-store",
    signal,
    headers: { "X-Hoxi-Computer": "true" },
    body: body ? JSON.stringify(body) : undefined,
  });
}
export const computerAPI = {
  permissions: (signal: AbortSignal) => request<ComputerPermissions>("permissions", signal),
  requestPermission: (permission: ComputerPermissionAction, signal: AbortSignal) => request<ComputerPermissions>("permissions", signal, undefined, { permission }),
  grounding: (signal: AbortSignal) => request<{ grounding: ComputerGroundingConfig }>("grounding", signal),
  setGrounding: (config: ComputerGroundingConfig, signal: AbortSignal) => request<{ grounding: ComputerGroundingConfig }>("grounding", signal, undefined, config, "PUT"),
  virtualDesktopStatus: (signal: AbortSignal, scope?: ComputerScope) => request<{ virtualDesktop: ComputerVirtualDesktopInfo }>("virtual-desktop", signal, scope),
  buildVirtualDesktopImage: (signal: AbortSignal, image?: string, baseImage?: string) => request<{ image: string; virtualDesktop: ComputerVirtualDesktopInfo }>("virtual-desktop", signal, undefined, { action: "build-image", ...(image ? { image } : {}), ...(baseImage ? { baseImage } : {}) }),
  startVirtualDesktop: (scope: ComputerScope, opts: ComputerVirtualDesktopStartOptions, signal: AbortSignal) => request<{ grant: ComputerGrant | null; virtualDesktop: ComputerVirtualDesktopInfo }>("virtual-desktop", signal, scope, { action: "start", ...opts }),
  stopVirtualDesktop: (scope: ComputerScope, signal: AbortSignal) => request<{ grant: ComputerGrant | null; virtualDesktop: ComputerVirtualDesktopInfo }>("virtual-desktop", signal, scope, { action: "stop" }),
  launchVirtualDesktopApp: (scope: ComputerScope, argv: string[], signal: AbortSignal) => request<{ pid: number }>("virtual-desktop", signal, scope, { action: "launch-app", argv }),
  apps: (signal: AbortSignal) => request<{ apps: ComputerApp[] }>("apps", signal),
  active: (signal: AbortSignal) => request<{ grants: ComputerGrant[] }>("active", signal),
  state: (scope: ComputerScope, signal: AbortSignal) => request<{ grant: ComputerGrant | null }>("state", signal, scope),
  grant: (scope: ComputerScope, appID: string, locale: string, signal: AbortSignal, autoApprove?: boolean) => request<{ grant: ComputerGrant | null }>("grant", signal, scope, { appID, locale, ...(autoApprove ? { autoApprove: true } : {}) }),
  revoke: (scope: ComputerScope, signal: AbortSignal, appID?: string, controlID?: string) => request<{ grant: null }>("revoke", signal, scope, { appID, controlID }),
  pause: (scope: ComputerScope, paused: boolean, signal: AbortSignal, appID?: string, controlID?: string) => request<{ grant: ComputerGrant | null }>("pause", signal, scope, { paused, appID, controlID }),
  setAutoApprove: (scope: ComputerScope, autoApprove: boolean, signal: AbortSignal, appID?: string, controlID?: string) => request<{ grant: ComputerGrant | null }>("pause", signal, scope, { autoApprove, appID, controlID }),
  setExecutionMode: (scope: ComputerScope, executionMode: ComputerExecutionMode, signal: AbortSignal, appID?: string, controlID?: string) => request<{ grant: ComputerGrant | null }>("pause", signal, scope, { executionMode, appID, controlID }),
  setBackgroundOnly: (enabled: boolean, signal: AbortSignal) => request<{ backgroundOnly: boolean }>("background-only", signal, undefined, { enabled }),
  setYieldToUser: (scope: ComputerScope, yieldToUser: boolean, signal: AbortSignal, appID?: string, controlID?: string) => request<{ grant: ComputerGrant | null }>("pause", signal, scope, { yieldToUser, appID, controlID }),
  observe: (scope: ComputerScope, windowID: string, signal: AbortSignal, withImage = true) => request<ComputerSnapshot>("action", signal, scope, { action: withImage ? "screenshot" : "state", ...(windowID ? { windowID } : {}) }),
  stop: (signal: AbortSignal) => request<{ stopped: boolean }>("stop", signal, undefined, {}),
};
