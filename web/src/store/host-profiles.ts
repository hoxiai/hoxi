// web/src/store/host-profiles.ts
import { createSignal } from "solid-js";
import {
  hostProfilesAPI,
  type DataProfileItem,
  type DataProfileKind,
  type DataProfileTestResult,
  type DataProfileTier,
  type DataProfileUpsertPayload,
  type OpenFileDialogResult,
  type RemoteHostItem,
  type RemoteHostProbeResponse,
  type RemoteHostUpsertPayload,
  type SSHAuthType,
  type SSHConfigHostItem,
  type SSHPortForwardItem,
} from "../services/host-profiles-api";

const [dataProfiles, setDataProfiles] = createSignal<DataProfileItem[]>([]);
const [sshForwards, setSSHForwards] = createSignal<SSHPortForwardItem[]>([]);
const [remoteHosts, setRemoteHosts] = createSignal<RemoteHostItem[]>([]);
let dataProfilesLoaded = false;
let inflightDataProfilesLoad: Promise<DataProfileItem[]> | null = null;
let dataProfilesLastAttemptAt = 0;
const DATA_PROFILES_RETRY_MS = 15_000;

export { dataProfiles, remoteHosts, sshForwards };

export type DataProfileFormKind = DataProfileKind | "gopanel";

export function isDataProfilesLoaded(): boolean {
  return dataProfilesLoaded;
}

export function isGoPanelDataProfile(
  item: Pick<DataProfileItem, "kind" | "headerKeys">,
): boolean {
  if (item.kind !== "http_api") return false;
  return (item.headerKeys ?? []).some((key) => {
    const lower = key.trim().toLowerCase();
    return lower === "x-auth" || lower === "entrancecode";
  });
}

export function deriveSSHConfigProfileId(
  alias: string,
  existingIds?: ReadonlySet<string>,
): string {
  const normalized = alias
    .trim()
    .replace(/[^a-zA-Z0-9._-]+/g, "-")
    .replace(/^[^a-zA-Z0-9]+/, "");
  const base = (normalized || "ssh-host").slice(0, 64);
  if (!existingIds || !existingIds.has(base)) {
    return base;
  }
  const withSuffix = (suffix: string) =>
    `${base.slice(0, Math.max(1, 64 - suffix.length))}${suffix}`;
  const sshCandidate = withSuffix("-ssh");
  if (!existingIds.has(sshCandidate)) {
    return sshCandidate;
  }
  for (let i = 2; i < 1000; i++) {
    const candidate = withSuffix(`-${i}`);
    if (!existingIds.has(candidate)) {
      return candidate;
    }
  }
  return base;
}

export function buildSSHConfigImportPayload(
  host: SSHConfigHostItem,
  existingIds?: ReadonlySet<string>,
): DataProfileUpsertPayload {
  const alias = host.alias.trim();
  const id = deriveSSHConfigProfileId(alias, existingIds);
  return {
    id,
    name: alias,
    kind: "ssh",
    host: alias,
    readOnly: true,
  };
}

const VALID_PROFILE_ID_RE = /^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$/;

export interface DataProfileFormDraft {
  id: string;
  name?: string;
  kind: DataProfileKind;
  preset?: "gopanel";
  description?: string;
  readOnly: boolean;
  tier?: DataProfileTier;
  isEdit?: boolean;
  baseUrl?: string;
  bearerToken?: string;
  headers?: Record<string, string>;
  gopanelAuthToken?: string;
  gopanelEntranceCode?: string;
  dbPath?: string;
  dsn?: string;
  host?: string;
  port?: string;
  username?: string;
  password?: string;
  database?: string;
  sslMode?: string;
  keyPath?: string;
  privateKey?: string;
  sshAuthMode?: SSHAuthType;
  certificatePath?: string;
  certificate?: string;
  clearCertificate?: boolean;
}

export interface ParsedDatabaseDSN {
  host?: string;
  port?: number;
  username?: string;
  password?: string;
  database?: string;
  sslMode?: string;
}

export interface ParsedSSHTarget {
  host: string;
  port?: number;
  username?: string;
}

export interface PrefilledDataProfileTarget {
  host?: string;
  port?: string;
  username?: string;
  database?: string;
}

function parsePortValue(raw: string): number {
  const trimmed = raw.trim();
  if (!/^\d+$/.test(trimmed)) {
    throw new Error("Port must be a number between 1 and 65535");
  }
  const num = Number(trimmed);
  if (!Number.isInteger(num) || num < 1 || num > 65535) {
    throw new Error("Port must be between 1 and 65535");
  }
  return num;
}

function safeDecodeURIComponent(raw: string, fieldName: string): string {
  try {
    return decodeURIComponent(raw);
  } catch {
    throw new Error(`Invalid URL encoding in DSN ${fieldName}`);
  }
}

function stripBrackets(host: string): string {
  return host.startsWith("[") && host.endsWith("]") ? host.slice(1, -1) : host;
}

function splitHostPort(raw: string): { host: string; port?: number } {
  const trimmed = raw.trim();
  if (!trimmed) return { host: "" };
  if (trimmed.startsWith("[")) {
    const closeIdx = trimmed.indexOf("]");
    if (closeIdx <= 1) {
      throw new Error("Invalid IPv6 host syntax");
    }
    const host = trimmed.slice(1, closeIdx);
    const rest = trimmed.slice(closeIdx + 1);
    if (!rest) return { host };
    if (!rest.startsWith(":")) {
      throw new Error("Invalid host:port syntax");
    }
    return { host, port: parsePortValue(rest.slice(1)) };
  }
  const firstColon = trimmed.indexOf(":");
  const lastColon = trimmed.lastIndexOf(":");
  if (firstColon > 0 && firstColon === lastColon) {
    return {
      host: trimmed.slice(0, lastColon),
      port: parsePortValue(trimmed.slice(lastColon + 1)),
    };
  }
  return { host: trimmed };
}

function parseKeyValueConnInfo(raw: string): ParsedDatabaseDSN {
  const result: ParsedDatabaseDSN = {};
  let i = 0;
  let matchedAny = false;
  while (i < raw.length) {
    while (i < raw.length && /\s/.test(raw[i])) i++;
    if (i >= raw.length) break;
    const eqIdx = raw.indexOf("=", i);
    if (eqIdx <= i) {
      throw new Error("Invalid database DSN");
    }
    const key = raw.slice(i, eqIdx).trim().toLowerCase();
    i = eqIdx + 1;
    let value = "";
    if (i < raw.length && (raw[i] === "'" || raw[i] === '"')) {
      const quote = raw[i++];
      let closed = false;
      while (i < raw.length) {
        if (raw[i] === "\\" && i + 1 < raw.length) {
          value += raw[i + 1];
          i += 2;
          continue;
        }
        if (raw[i] === quote) {
          i++;
          closed = true;
          break;
        }
        value += raw[i++];
      }
      if (!closed) {
        throw new Error("Unterminated quote in database DSN");
      }
    } else {
      const start = i;
      while (i < raw.length && !/\s/.test(raw[i])) i++;
      value = raw.slice(start, i);
    }
    switch (key) {
      case "host":
      case "hostaddr":
        if (value) {
          result.host = value;
          matchedAny = true;
        }
        break;
      case "port":
        if (value) {
          result.port = parsePortValue(value);
          matchedAny = true;
        }
        break;
      case "user":
      case "username":
        if (value) {
          result.username = value;
          matchedAny = true;
        }
        break;
      case "password":
        if (value) {
          result.password = value;
          matchedAny = true;
        }
        break;
      case "dbname":
      case "database":
        if (value) {
          result.database = value;
          matchedAny = true;
        }
        break;
      case "sslmode":
      case "ssl-mode":
      case "ssl_mode":
        if (value) {
          result.sslMode = value;
          matchedAny = true;
        }
        break;
      default:
        break;
    }
  }
  if (!matchedAny) {
    throw new Error("Invalid database DSN");
  }
  return result;
}

export function parseDatabaseDSN(raw: string, kind: "postgres" | "mysql"): ParsedDatabaseDSN {
  const trimmed = raw.trim();
  if (!trimmed) return {};

  if (/^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//.test(trimmed)) {
    let parsed: URL;
    try {
      parsed = new URL(trimmed);
    } catch {
      throw new Error("Invalid database DSN URL");
    }
    const proto = parsed.protocol.replace(/:$/, "").toLowerCase();
    const validSchemes = kind === "postgres" ? ["postgres", "postgresql"] : ["mysql"];
    if (!validSchemes.includes(proto)) {
      throw new Error(`DSN scheme ${proto}:// does not match ${kind}`);
    }
    const host = stripBrackets(parsed.hostname.trim());
    if (!host) {
      throw new Error("Database DSN is missing a host");
    }
    const out: ParsedDatabaseDSN = { host };
    if (parsed.port) {
      out.port = parsePortValue(parsed.port);
    }
    if (parsed.username) {
      out.username = safeDecodeURIComponent(parsed.username, "username");
    }
    if (parsed.password) {
      out.password = safeDecodeURIComponent(parsed.password, "password");
    }
    const dbName = parsed.pathname.replace(/^\/+/, "");
    if (dbName) {
      out.database = safeDecodeURIComponent(dbName, "database");
    }
    const sslMode =
      parsed.searchParams.get("sslmode") ||
      parsed.searchParams.get("ssl-mode") ||
      parsed.searchParams.get("ssl_mode") ||
      (kind === "mysql" ? parsed.searchParams.get("tls") : null);
    if (sslMode && sslMode.trim()) {
      out.sslMode = sslMode.trim();
    }
    return out;
  }

  // Go-MySQL-Driver format: user:pass@tcp(host:3306)/dbname?params
  if (kind === "mysql") {
    const goMySQL = /^(?:([^:@/]+)(?::([^@/]*))?@)?tcp\(([^)]+)\)\/([^?]*)(?:\?(.*))?$/i.exec(trimmed);
    if (goMySQL) {
      const [, user, pass, addr, db, query] = goMySQL;
      const { host, port } = splitHostPort(addr);
      if (!host) {
        throw new Error("MySQL DSN is missing a host");
      }
      const out: ParsedDatabaseDSN = { host };
      if (port) out.port = port;
      if (user) out.username = user;
      if (pass) out.password = pass;
      if (db) out.database = db;
      if (query) {
        const params = new URLSearchParams(query);
        const sslMode = params.get("ssl-mode") || params.get("sslmode") || params.get("tls");
        if (sslMode && sslMode.trim()) out.sslMode = sslMode.trim();
      }
      return out;
    }
  }

  if (trimmed.includes("=")) {
    return parseKeyValueConnInfo(trimmed);
  }

  throw new Error("Invalid database DSN");
}

export function parseSSHTarget(raw: string): ParsedSSHTarget {
  let trimmed = raw.trim();
  if (/^ssh:\/\//i.test(trimmed)) {
    trimmed = trimmed.slice("ssh://".length);
  }
  let username: string | undefined;
  let hostPort = trimmed;
  const atIdx = trimmed.indexOf("@");
  if (atIdx > 0) {
    username = trimmed.slice(0, atIdx).trim() || undefined;
    hostPort = trimmed.slice(atIdx + 1).trim();
  }
  const { host, port } = splitHostPort(hostPort);
  return { host, port, username };
}

export function parseDataProfileTargetHint(item: DataProfileItem): PrefilledDataProfileTarget {
  const hint = (item.targetHint ?? "").trim();
  if (!hint) return {};
  if (item.kind === "postgres" || item.kind === "mysql") {
    try {
      const parsed = new URL(hint);
      return {
        host: stripBrackets(parsed.hostname.trim()) || undefined,
        port: parsed.port || undefined,
        database: parsed.pathname.replace(/^\/+/, "") || undefined,
      };
    } catch {
      return {};
    }
  }
  if (item.kind === "ssh") {
    try {
      const parsed = parseSSHTarget(hint);
      return {
        host: parsed.host || undefined,
        port: parsed.port ? String(parsed.port) : undefined,
        username: parsed.username || undefined,
      };
    } catch {
      return {};
    }
  }
  return {};
}

export function buildDataProfilePayload(draft: DataProfileFormDraft): DataProfileUpsertPayload {
  const cleanId = draft.id.trim();
  if (!VALID_PROFILE_ID_RE.test(cleanId)) {
    throw new Error("Profile ID must start with a letter or digit and use only letters, digits, '.', '_', or '-'");
  }
  const payload: DataProfileUpsertPayload = {
    id: cleanId,
    kind: draft.kind,
    readOnly: draft.readOnly,
  };
  const name = (draft.name ?? "").trim();
  if (name) payload.name = name;
  const description = (draft.description ?? "").trim();
  if (description) payload.description = description;

  const explicitPort = (draft.port ?? "").trim() ? parsePortValue(draft.port ?? "") : undefined;

  if (draft.kind === "http_api" || draft.preset === "gopanel") {
    payload.kind = "http_api";
    const baseUrl = (draft.baseUrl ?? "").trim();
    const bearerToken = (draft.bearerToken ?? "").trim();
    if (!draft.isEdit && !baseUrl) {
      throw new Error("Base URL is required for HTTP API profile");
    }
    if (baseUrl) payload.baseUrl = baseUrl;
    if (bearerToken) payload.bearerToken = bearerToken;

    const mergedHeaders: Record<string, string> = {};
    if (draft.headers) {
      for (const [k, v] of Object.entries(draft.headers)) {
        const cleanKey = k.trim();
        const cleanVal = v.trim();
        if (cleanKey && cleanVal) {
          mergedHeaders[cleanKey] = cleanVal;
        }
      }
    }
    const gpToken = (draft.gopanelAuthToken ?? "").trim();
    const gpEntrance = (draft.gopanelEntranceCode ?? "").trim();
    if (gpToken) mergedHeaders["X-Auth"] = gpToken;
    if (gpEntrance) mergedHeaders["EntranceCode"] = gpEntrance;
    if (Object.keys(mergedHeaders).length > 0) {
      payload.headers = mergedHeaders;
    }
    return payload;
  }

  if (draft.kind === "sqlite") {
    const dbPath = (draft.dbPath ?? "").trim();
    if (!draft.isEdit && !dbPath) {
      throw new Error("Database path is required for SQLite profile");
    }
    if (dbPath) payload.dbPath = dbPath;
    return payload;
  }

  if (draft.kind === "postgres" || draft.kind === "mysql") {
    let rawHost = (draft.host ?? "").trim();
    let rawDSN = (draft.dsn ?? "").trim();
    if (!rawDSN && /^(?:postgres(?:ql)?|mysql):\/\//i.test(rawHost)) {
      rawDSN = rawHost;
      rawHost = "";
    }
    const fromDSN = rawDSN ? parseDatabaseDSN(rawDSN, draft.kind) : {};
    const host = rawHost || fromDSN.host || "";
    const port = explicitPort ?? fromDSN.port;
    const username = (draft.username ?? "").trim() || fromDSN.username || "";
    const password = (draft.password ?? "").trim() || fromDSN.password || "";
    const database = (draft.database ?? "").trim() || fromDSN.database || "";
    const sslMode = (draft.sslMode ?? "").trim() || fromDSN.sslMode || "";

    if (!draft.isEdit && !host) {
      throw new Error("Database host or DSN is required");
    }
    if (host) payload.host = host;
    if (port !== undefined) payload.port = port;
    if (username) payload.username = username;
    if (password) payload.password = password;
    if (database) payload.database = database;
    if (sslMode) payload.sslMode = sslMode;
    return payload;
  }

  // SSH
  const rawSSHHost = (draft.host ?? "").trim();
  const parsedSSH = rawSSHHost ? parseSSHTarget(rawSSHHost) : { host: "" };
  const host = parsedSSH.host;
  const port = explicitPort ?? parsedSSH.port;
  const username = (draft.username ?? "").trim() || parsedSSH.username || "";
  const keyPath = (draft.keyPath ?? "").trim();
  const privateKey = (draft.privateKey ?? "").trim();
  const certificatePath = (draft.certificatePath ?? "").trim();
  const certificate = (draft.certificate ?? "").trim();

  if (!draft.isEdit && !host) {
    throw new Error("Host is required for SSH profile");
  }
  if (host) payload.host = host;
  if (port !== undefined) payload.port = port;
  if (username) payload.username = username;

  if (draft.sshAuthMode === "agent") {
    if (draft.isEdit) payload.clearAuth = true;
  } else if (draft.sshAuthMode === "key_file") {
    if (keyPath) payload.keyPath = keyPath;
  } else if (draft.sshAuthMode === "private_key") {
    if (privateKey) payload.privateKey = privateKey;
  } else {
    if (keyPath) payload.keyPath = keyPath;
    if (privateKey) payload.privateKey = privateKey;
  }

  if (draft.clearCertificate) {
    payload.clearCertificate = true;
  } else if (certificate) {
    payload.certificate = certificate;
  } else if (certificatePath) {
    payload.certificatePath = certificatePath;
  }

  if (draft.tier === "production" || draft.tier === "standard") {
    payload.tier = draft.tier;
  }
  return payload;
}

export async function loadDataProfiles(): Promise<DataProfileItem[]> {
  const list = await hostProfilesAPI.listDataProfiles();
  dataProfilesLoaded = true;
  setDataProfiles(list);
  return list;
}

export async function ensureDataProfilesLoaded(force = false): Promise<DataProfileItem[]> {
  if (dataProfilesLoaded || dataProfiles().length > 0) {
    return dataProfiles();
  }
  if (inflightDataProfilesLoad) {
    return inflightDataProfilesLoad;
  }
  if (!force && Date.now() - dataProfilesLastAttemptAt < DATA_PROFILES_RETRY_MS) {
    return dataProfiles();
  }
  dataProfilesLastAttemptAt = Date.now();
  const req = loadDataProfiles().finally(() => {
    if (inflightDataProfilesLoad === req) {
      inflightDataProfilesLoad = null;
    }
  });
  inflightDataProfilesLoad = req;
  return req;
}

export async function loadSSHConfigHosts(): Promise<SSHConfigHostItem[]> {
  return hostProfilesAPI.listSSHConfigHosts();
}

export async function pickSSHKeyOrCertFile(
  preset: "ssh-key" | "ssh-cert",
  title: string,
): Promise<OpenFileDialogResult> {
  return hostProfilesAPI.pickSSHFile(preset, title);
}

export async function loadSSHForwards(): Promise<SSHPortForwardItem[]> {
  const list = await hostProfilesAPI.listSSHForwards();
  setSSHForwards(list);
  return list;
}

export async function stopSSHForward(id: string): Promise<SSHPortForwardItem[]> {
  const list = await hostProfilesAPI.stopSSHForward(id);
  setSSHForwards(list);
  return list;
}

export async function upsertDataProfile(payload: DataProfileUpsertPayload): Promise<DataProfileItem> {
  const saved = await hostProfilesAPI.saveDataProfile(payload);
  await loadDataProfiles();
  return saved;
}

export async function removeDataProfile(id: string): Promise<void> {
  await hostProfilesAPI.deleteDataProfile(id);
  setDataProfiles((prev) => prev.filter((item) => item.id !== id));
}

export async function runDataProfileTest(id: string): Promise<DataProfileTestResult> {
  return hostProfilesAPI.testDataProfile(id);
}

export async function loadRemoteHosts(): Promise<RemoteHostItem[]> {
  const list = await hostProfilesAPI.listRemoteHosts();
  setRemoteHosts(list);
  return list;
}

export async function upsertRemoteHost(payload: RemoteHostUpsertPayload): Promise<RemoteHostItem> {
  const saved = await hostProfilesAPI.saveRemoteHost(payload);
  await loadRemoteHosts();
  return saved;
}

export async function removeRemoteHost(id: string): Promise<void> {
  await hostProfilesAPI.deleteRemoteHost(id);
  setRemoteHosts((prev) => prev.filter((item) => item.id !== id));
}

export async function probeRemoteHostById(id: string): Promise<RemoteHostProbeResponse> {
  const res = await hostProfilesAPI.probeRemoteHost(id);
  if (res?.host?.id) {
    setRemoteHosts((prev) =>
      prev.map((item) => (item.id === res.host.id ? res.host : item))
    );
  }
  return res;
}
