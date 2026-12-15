// web/src/services/host-profiles-api.ts
import { requestJSON } from "./http";

export type DataProfileKind = "http_api" | "sqlite" | "postgres" | "mysql" | "ssh";
export type DataProfileTier = "standard" | "production";
export type SSHAuthType = "key_file" | "private_key" | "agent";

export interface OpenFileDialogResult {
  path: string;
  canceled?: boolean;
  unavailable?: boolean;
  error?: string;
}

export interface DataProfileItem {
  id: string;
  name: string;
  kind: DataProfileKind;
  description?: string;
  readOnly: boolean;
  tier?: DataProfileTier;
  targetHint?: string;
  hasAuth: boolean;
  authType?: SSHAuthType;
  keyHint?: string;
  hasCertificate?: boolean;
  certificateHint?: string;
  headerKeys?: string[];
  updatedAt: number;
}

export interface DataProfileUpsertPayload {
  id: string;
  name?: string;
  kind: DataProfileKind;
  description?: string;
  readOnly: boolean;
  tier?: DataProfileTier;
  baseUrl?: string;
  bearerToken?: string;
  headers?: Record<string, string>;
  host?: string;
  port?: number;
  username?: string;
  password?: string;
  database?: string;
  dbPath?: string;
  sslMode?: string;
  keyPath?: string;
  privateKey?: string;
  certificatePath?: string;
  certificate?: string;
  clearAuth?: boolean;
  clearCertificate?: boolean;
}

export interface SSHPortForwardItem {
  id: string;
  profileID: string;
  sessionID?: string;
  remoteHost: string;
  remotePort: number;
  localHost: string;
  localPort: number;
  previewUrl: string;
  createdAt: number;
  expiresAt: number;
}

export interface DataProfileTestResult {
  ok: boolean;
  profile?: string;
  kind?: DataProfileKind;
  latencyMs?: string | number;
  error?: string;
}

export interface SSHConfigHostItem {
  alias: string;
  port?: number;
  username?: string;
}

export interface RemoteHostItem {
  id: string;
  name: string;
  url: string;
  hasToken: boolean;
  defaultDir?: string;
  platform?: string;
  arch?: string;
  version?: string;
  lastSeenAt?: number;
  lastLatencyMs?: number;
  updatedAt: number;
}

export interface RemoteHostUpsertPayload {
  id?: string;
  name?: string;
  url?: string;
  token?: string;
  pairUri?: string;
  defaultDir?: string;
}

export interface RemoteHostProbeResponse {
  ok: boolean;
  latencyMs: number;
  host: RemoteHostItem;
  error?: string;
  info?: {
    hostId?: string;
    name: string;
    hostname: string;
    version: string;
    platform: string;
    arch: string;
    rootDir: string;
    engine: string;
  };
}

function normalizeSSHForward(raw: SSHPortForwardItem & { profile?: string }): SSHPortForwardItem {
  return {
    ...raw,
    profileID: raw.profileID || raw.profile || "",
  };
}

export const hostProfilesAPI = {
  async listDataProfiles(): Promise<DataProfileItem[]> {
    const res = await requestJSON<{ profiles?: DataProfileItem[] }>("/api/hoxi/dataprofiles");
    return Array.isArray(res?.profiles) ? res.profiles : [];
  },

  async saveDataProfile(payload: DataProfileUpsertPayload): Promise<DataProfileItem> {
    const res = await requestJSON<{ profile?: DataProfileItem } | DataProfileItem>(
      "/api/hoxi/dataprofiles",
      {
        method: "POST",
        body: JSON.stringify(payload),
      }
    );
    if (res && typeof res === "object" && "profile" in res && res.profile) {
      return res.profile;
    }
    return res as DataProfileItem;
  },

  async deleteDataProfile(id: string): Promise<void> {
    await requestJSON(`/api/hoxi/dataprofiles?id=${encodeURIComponent(id)}`, {
      method: "DELETE",
    });
  },

  testDataProfile(id: string): Promise<DataProfileTestResult> {
    return requestJSON<DataProfileTestResult>("/api/hoxi/dataprofiles/test", {
      method: "POST",
      body: JSON.stringify({ id }),
    });
  },

  async listSSHConfigHosts(): Promise<SSHConfigHostItem[]> {
    const res = await requestJSON<{ hosts?: SSHConfigHostItem[] }>("/api/hoxi/dataprofiles/ssh-hosts");
    return Array.isArray(res?.hosts) ? res.hosts : [];
  },

  pickSSHFile(preset: "ssh-key" | "ssh-cert", title: string): Promise<OpenFileDialogResult> {
    return requestJSON<OpenFileDialogResult>("/api/hoxi/dialog/open-file", {
      method: "POST",
      body: JSON.stringify({ preset, title }),
    });
  },

  async listSSHForwards(): Promise<SSHPortForwardItem[]> {
    const res = await requestJSON<{ forwards?: Array<SSHPortForwardItem & { profile?: string }> }>(
      "/api/hoxi/dataprofiles/forwards",
    );
    return Array.isArray(res?.forwards) ? res.forwards.map(normalizeSSHForward) : [];
  },

  async stopSSHForward(id: string): Promise<SSHPortForwardItem[]> {
    const res = await requestJSON<{ forwards?: Array<SSHPortForwardItem & { profile?: string }> }>(
      `/api/hoxi/dataprofiles/forwards/${encodeURIComponent(id)}`,
      { method: "DELETE" },
    );
    return Array.isArray(res?.forwards) ? res.forwards.map(normalizeSSHForward) : [];
  },

  async listRemoteHosts(): Promise<RemoteHostItem[]> {
    const res = await requestJSON<{ hosts?: RemoteHostItem[] }>("/api/hoxi/hosts");
    return Array.isArray(res?.hosts) ? res.hosts : [];
  },

  saveRemoteHost(payload: RemoteHostUpsertPayload): Promise<RemoteHostItem> {
    return requestJSON<RemoteHostItem>("/api/hoxi/hosts", {
      method: "POST",
      body: JSON.stringify(payload),
    });
  },

  async deleteRemoteHost(id: string): Promise<void> {
    await requestJSON(`/api/hoxi/hosts?id=${encodeURIComponent(id)}`, {
      method: "DELETE",
    });
  },

  probeRemoteHost(id: string): Promise<RemoteHostProbeResponse> {
    return requestJSON<RemoteHostProbeResponse>("/api/hoxi/hosts/probe", {
      method: "POST",
      body: JSON.stringify({ id }),
    });
  },
};
