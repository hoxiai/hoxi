// web/src/__tests__/data-profiles.test.ts
import {
  hostProfilesAPI,
  type DataProfileItem,
  type DataProfileUpsertPayload,
} from "../services/host-profiles-api";
import {
  buildDataProfilePayload,
  buildSSHConfigImportPayload,
  dataProfiles,
  isGoPanelDataProfile,
  loadDataProfiles,
  loadSSHConfigHosts,
  loadSSHForwards,
  parseDatabaseDSN,
  parseDataProfileTargetHint,
  pickSSHKeyOrCertFile,
  removeDataProfile,
  runDataProfileTest,
  sshForwards,
  stopSSHForward,
  upsertDataProfile,
} from "../store/host-profiles";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

function makeJSONResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("data profiles wire alignment and form builders", () => {
  it("parses postgres and mysql DSNs into structured Go Profile fields", () => {
    const pg = parseDatabaseDSN(
      "postgres://alice:p%40ss%2Fword@db.internal:5433/analytics?sslmode=require",
      "postgres",
    );
    assertDeepEqual(pg, {
      host: "db.internal",
      port: 5433,
      username: "alice",
      password: "p@ss/word",
      database: "analytics",
      sslMode: "require",
    });

    const pgKV = parseDatabaseDSN(
      "host=10.0.0.4 port=5432 user=ro password='my secret' dbname=metrics sslmode=verify-full",
      "postgres",
    );
    assertDeepEqual(pgKV, {
      host: "10.0.0.4",
      port: 5432,
      username: "ro",
      password: "my secret",
      database: "metrics",
      sslMode: "verify-full",
    });

    const mysql = parseDatabaseDSN("shop_ro:pw123@tcp(mysql.internal:3307)/orders?tls=preferred", "mysql");
    assertDeepEqual(mysql, {
      host: "mysql.internal",
      port: 3307,
      username: "shop_ro",
      password: "pw123",
      database: "orders",
      sslMode: "preferred",
    });
  });

  it("builds authoritative Go Profile payloads for every kind without legacy fields", () => {
    const httpPayload = buildDataProfilePayload({
      id: "billing-api",
      kind: "http_api",
      description: "Billing",
      baseUrl: "https://api.example.com/v1",
      bearerToken: "tok_123",
      readOnly: true,
    });
    assertDeepEqual(httpPayload, {
      id: "billing-api",
      kind: "http_api",
      readOnly: true,
      description: "Billing",
      baseUrl: "https://api.example.com/v1",
      bearerToken: "tok_123",
    });

    const sqlitePayload = buildDataProfilePayload({
      id: "local-db",
      kind: "sqlite",
      dbPath: "/var/data/app.db",
      readOnly: true,
    });
    assertDeepEqual(sqlitePayload, {
      id: "local-db",
      kind: "sqlite",
      readOnly: true,
      dbPath: "/var/data/app.db",
    });

    // DSN fields are expanded cleanly and explicit structured fields override DSN values.
    const pgPayload = buildDataProfilePayload({
      id: "prod-pg",
      kind: "postgres",
      dsn: "postgres://ro:dsn_pw@pg.internal:5432/analytics?sslmode=prefer",
      sslMode: "require",
      readOnly: true,
    });
    assertDeepEqual(pgPayload, {
      id: "prod-pg",
      kind: "postgres",
      readOnly: true,
      host: "pg.internal",
      port: 5432,
      username: "ro",
      password: "dsn_pw",
      database: "analytics",
      sslMode: "require",
    });
    assertEqual(Object.prototype.hasOwnProperty.call(pgPayload, "dsn"), false);

    const sshPayload = buildDataProfilePayload({
      id: "edge-ssh",
      kind: "ssh",
      host: "deploy@10.0.0.5:2222",
      keyPath: "~/.ssh/id_ed25519",
      readOnly: true,
    });
    assertDeepEqual(sshPayload, {
      id: "edge-ssh",
      kind: "ssh",
      readOnly: true,
      host: "10.0.0.5",
      port: 2222,
      username: "deploy",
      keyPath: "~/.ssh/id_ed25519",
    });

    // GoPanel preset stores as kind="http_api" and maps X-Auth & optional EntranceCode into headers.
    const gpPayload = buildDataProfilePayload({
      id: "gp-prod",
      kind: "http_api",
      preset: "gopanel",
      description: "Production GoPanel",
      baseUrl: "https://panel.example.com",
      gopanelAuthToken: "gp_tok_secret_123",
      gopanelEntranceCode: "gate_99",
      readOnly: true,
    });
    assertDeepEqual(gpPayload, {
      id: "gp-prod",
      kind: "http_api",
      readOnly: true,
      description: "Production GoPanel",
      baseUrl: "https://panel.example.com",
      headers: {
        "X-Auth": "gp_tok_secret_123",
        EntranceCode: "gate_99",
      },
    });

    // GoPanel preset without optional EntranceCode omits EntranceCode cleanly.
    const gpMinimal = buildDataProfilePayload({
      id: "gp-stage",
      kind: "http_api",
      preset: "gopanel",
      baseUrl: "https://stage.example.com",
      gopanelAuthToken: "gp_stage_tok",
      readOnly: true,
    });
    assertDeepEqual(gpMinimal, {
      id: "gp-stage",
      kind: "http_api",
      readOnly: true,
      baseUrl: "https://stage.example.com",
      headers: {
        "X-Auth": "gp_stage_tok",
      },
    });

    // Editing a GoPanel preset with blank token/entrance omits headers so backend preserves stored values.
    const gpEdit = buildDataProfilePayload({
      id: "gp-prod",
      kind: "http_api",
      preset: "gopanel",
      readOnly: false,
      isEdit: true,
    });
    assertDeepEqual(gpEdit, {
      id: "gp-prod",
      kind: "http_api",
      readOnly: false,
    });

    assertEqual(isGoPanelDataProfile({ kind: "http_api", headerKeys: ["X-Auth"] }), true);
    assertEqual(isGoPanelDataProfile({ kind: "http_api", headerKeys: ["Authorization"] }), false);
    assertEqual(isGoPanelDataProfile({ kind: "ssh", headerKeys: ["X-Auth"] }), false);

    // SSH config alias import preserves alias in host, sets readOnly=true, and disambiguates duplicate IDs.
    const sshImport = buildSSHConfigImportPayload(
      { alias: "prod-node", port: 2222, username: "deploy" },
      new Set(["other-id"]),
    );
    assertDeepEqual(sshImport, {
      id: "prod-node",
      name: "prod-node",
      kind: "ssh",
      host: "prod-node",
      readOnly: true,
    });
    const sshImportDedup = buildSSHConfigImportPayload(
      { alias: "prod-node" },
      new Set(["prod-node"]),
    );
    assertEqual(sshImportDedup.id, "prod-node-ssh");
    assertEqual(sshImportDedup.host, "prod-node");
  });

  it("extracts edit prefills from PublicProfile.targetHint without truncating paths", () => {
    const pgPrefill = parseDataProfileTargetHint({
      id: "prod-pg",
      name: "prod-pg",
      kind: "postgres",
      readOnly: true,
      targetHint: "postgres://pg.internal:5433/analytics",
      hasAuth: true,
      updatedAt: 1,
    });
    assertDeepEqual(pgPrefill, { host: "pg.internal", port: "5433", database: "analytics" });

    const sshPrefill = parseDataProfileTargetHint({
      id: "edge-ssh",
      name: "edge-ssh",
      kind: "ssh",
      readOnly: true,
      targetHint: "ssh://deploy@10.0.0.5:2222",
      hasAuth: true,
      updatedAt: 1,
    });
    assertDeepEqual(sshPrefill, { host: "10.0.0.5", port: "2222", username: "deploy" });

    const sqlitePrefill = parseDataProfileTargetHint({
      id: "local-db",
      name: "local-db",
      kind: "sqlite",
      readOnly: true,
      targetHint: "sqlite:app.db",
      hasAuth: false,
      updatedAt: 1,
    });
    assertDeepEqual(sqlitePrefill, {});

    // Editing with blank secrets and blank baseUrl omits them so the backend preserves stored values.
    const editPayload = buildDataProfilePayload({
      id: "billing-api",
      kind: "http_api",
      readOnly: false,
      isEdit: true,
    });
    assertDeepEqual(editPayload, {
      id: "billing-api",
      kind: "http_api",
      readOnly: false,
    });
  });

  it("unwraps {profile} on save, sends {id} on test, and supports list/edit/delete over fetch", async () => {
    const origFetch = globalThis.fetch;
    const stored = new Map<string, { raw: DataProfileUpsertPayload; pub: DataProfileItem }>();
    const calls: Array<{ url: string; method: string; body?: Record<string, unknown> }> = [];

    globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = (init?.method || "GET").toUpperCase();
      const body = typeof init?.body === "string" && init.body ? (JSON.parse(init.body) as Record<string, unknown>) : undefined;
      calls.push({ url, method, body });

      if (url === "/api/hoxi/dataprofiles/ssh-hosts" && method === "GET") {
        return makeJSONResponse({
          hosts: [{ alias: "prod-alias", port: 2222, username: "root" }],
        });
      }
      if (url === "/api/hoxi/dataprofiles" && method === "GET") {
        return makeJSONResponse({ profiles: Array.from(stored.values()).map((entry) => entry.pub) });
      }
      if (url === "/api/hoxi/dataprofiles" && method === "POST") {
        const p = body as unknown as DataProfileUpsertPayload;
        const prev = stored.get(p.id)?.raw;
        const merged: DataProfileUpsertPayload = prev
          ? {
              ...prev,
              ...p,
              bearerToken: p.bearerToken || prev.bearerToken,
              password: p.password || prev.password,
              baseUrl: p.baseUrl || prev.baseUrl,
            }
          : p;
        const pub: DataProfileItem = {
          id: merged.id,
          name: merged.name || merged.id,
          kind: merged.kind,
          description: merged.description,
          readOnly: merged.readOnly,
          targetHint:
            merged.kind === "http_api"
              ? merged.baseUrl
              : merged.kind === "postgres"
                ? `postgres://${merged.host || "127.0.0.1"}:${merged.port || 5432}/${merged.database || ""}`
                : merged.kind === "sqlite"
                  ? `sqlite:${(merged.dbPath || "").split("/").pop()}`
                  : `ssh://${merged.username ? `${merged.username}@` : ""}${merged.host}:${merged.port || 22}`,
          hasAuth: Boolean(merged.bearerToken || merged.password || merged.keyPath || merged.privateKey),
          updatedAt: 1700000000000,
        };
        stored.set(merged.id, { raw: merged, pub });
        return makeJSONResponse({ profile: pub });
      }
      if (url === "/api/hoxi/dataprofiles/test" && method === "POST") {
        const id = typeof body?.id === "string" ? body.id : "";
        if (!id || !stored.has(id)) {
          return makeJSONResponse({ ok: false, error: "profile handle id is required" }, 502);
        }
        return makeJSONResponse({ ok: true, profile: id, kind: stored.get(id)!.pub.kind, latencyMs: "4ms" });
      }
      if (url.startsWith("/api/hoxi/dataprofiles?id=") && method === "DELETE") {
        const id = decodeURIComponent(url.split("?id=")[1] || "");
        stored.delete(id);
        return makeJSONResponse({ removed: true });
      }
      return makeJSONResponse({ error: "not found" }, 404);
    }) as typeof fetch;

    try {
      const savedPG = await upsertDataProfile(
        buildDataProfilePayload({
          id: "prod-pg",
          kind: "postgres",
          host: "pg.internal",
          port: "5432",
          username: "ro",
          password: "secret_pg_password",
          database: "app",
          readOnly: true,
        }),
      );
      assertEqual(savedPG.id, "prod-pg");
      assertEqual(savedPG.targetHint, "postgres://pg.internal:5432/app");
      assertEqual(savedPG.hasAuth, true);
      assertEqual(dataProfiles().length, 1);

      // Edit without re-entering password — must preserve auth.
      const editedPG = await upsertDataProfile(
        buildDataProfilePayload({
          id: "prod-pg",
          kind: "postgres",
          host: "pg2.internal",
          port: "5433",
          database: "app_v2",
          readOnly: false,
          isEdit: true,
        }),
      );
      assertEqual(editedPG.targetHint, "postgres://pg2.internal:5433/app_v2");
      assertEqual(editedPG.hasAuth, true);
      assertEqual(editedPG.readOnly, false);

      // Test must send {"id": "prod-pg"} (not {"profile": ...}).
      const testRes = await runDataProfileTest("prod-pg");
      assertEqual(testRes.ok, true);
      assertEqual(testRes.profile, "prod-pg");
      const testCall = calls.find((c) => c.url === "/api/hoxi/dataprofiles/test");
      assertTrue(Boolean(testCall), "expected POST /api/hoxi/dataprofiles/test");
      assertDeepEqual(testCall!.body, { id: "prod-pg" });

      // Direct API save also unwraps {profile} cleanly.
      const directSaved = await hostProfilesAPI.saveDataProfile({
        id: "local-sqlite",
        kind: "sqlite",
        dbPath: "/tmp/demo.db",
        readOnly: true,
      });
      assertEqual(directSaved.id, "local-sqlite");
      assertEqual(directSaved.targetHint, "sqlite:demo.db");

      const sshAliases = await loadSSHConfigHosts();
      assertEqual(sshAliases.length, 1);
      assertEqual(sshAliases[0].alias, "prod-alias");
      assertEqual(sshAliases[0].port, 2222);

      const listed = await loadDataProfiles();
      assertEqual(listed.length, 2);

      await removeDataProfile("prod-pg");
      assertEqual(dataProfiles().length, 1);
      assertEqual(dataProfiles()[0].id, "local-sqlite");
    } finally {
      globalThis.fetch = origFetch;
      // Reset signal state cleanly.
      const origAPI = hostProfilesAPI.listDataProfiles;
      hostProfilesAPI.listDataProfiles = async () => [];
      await loadDataProfiles();
      hostProfilesAPI.listDataProfiles = origAPI;
    }
  });

  it("wires SSH environment tier and loopback port forwards list/stop", async () => {
    const prodPayload = buildDataProfilePayload({
      id: "prod-web",
      kind: "ssh",
      host: "deploy@prod.example.com:2222",
      readOnly: true,
      tier: "production",
    });
    assertEqual(prodPayload.tier, "production");
    assertEqual(prodPayload.host, "prod.example.com");
    assertEqual(prodPayload.port, 2222);

    const origFetch = globalThis.fetch;
    const active = [
      {
        id: "fwd_abc1",
        profileID: "prod-web",
        remoteHost: "127.0.0.1",
        remotePort: 3000,
        localHost: "127.0.0.1",
        localPort: 41234,
        previewUrl: "http://127.0.0.1:41234",
        createdAt: 1000,
        expiresAt: 2000,
      },
    ];
    try {
      globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        const method = (init?.method ?? "GET").toUpperCase();
        if (url === "/api/hoxi/dataprofiles/forwards" && method === "GET") {
          return makeJSONResponse({ forwards: active });
        }
        if (url === "/api/hoxi/dataprofiles/forwards/fwd_abc1" && method === "DELETE") {
          return makeJSONResponse({ stopped: true, forwards: [] });
        }
        return makeJSONResponse({ error: "unexpected" }, 404);
      }) as typeof fetch;

      const list = await loadSSHForwards();
      assertEqual(list.length, 1);
      assertEqual(sshForwards()[0].id, "fwd_abc1");

      const afterStop = await stopSSHForward("fwd_abc1");
      assertEqual(afterStop.length, 0);
      assertEqual(sshForwards().length, 0);
    } finally {
      globalThis.fetch = origFetch;
    }
  });

  it("builds manual IP SSH payloads with auth mode, certificate, clear flags, and native file picker API", async () => {
    const filePayload = buildDataProfilePayload({
      id: "edge-1",
      kind: "ssh",
      host: "192.168.10.22",
      port: "2222",
      username: "root",
      readOnly: true,
      sshAuthMode: "key_file",
      keyPath: "/Users/dev/.ssh/edge.pem",
      privateKey: "should-be-ignored-in-key-file-mode",
      certificatePath: "/Users/dev/.ssh/edge-cert.pub",
    });
    assertEqual(filePayload.host, "192.168.10.22");
    assertEqual(filePayload.port, 2222);
    assertEqual(filePayload.username, "root");
    assertEqual(filePayload.keyPath, "/Users/dev/.ssh/edge.pem");
    assertEqual(filePayload.privateKey, undefined);
    assertEqual(filePayload.certificatePath, "/Users/dev/.ssh/edge-cert.pub");

    const pemPayload = buildDataProfilePayload({
      id: "edge-2",
      kind: "ssh",
      host: "10.0.0.8",
      username: "deploy",
      readOnly: false,
      sshAuthMode: "private_key",
      keyPath: "/ignored/path",
      privateKey: "-----BEGIN OPENSSH PRIVATE KEY-----\nTEST\n-----END OPENSSH PRIVATE KEY-----",
      certificate: "ssh-ed25519-cert-v01@openssh.com AAAACERT",
    });
    assertEqual(pemPayload.keyPath, undefined);
    assertTrue(Boolean(pemPayload.privateKey?.includes("BEGIN OPENSSH PRIVATE KEY")));
    assertEqual(pemPayload.certificate, "ssh-ed25519-cert-v01@openssh.com AAAACERT");

    const agentEditPayload = buildDataProfilePayload({
      id: "edge-2",
      kind: "ssh",
      isEdit: true,
      host: "10.0.0.8",
      readOnly: true,
      sshAuthMode: "agent",
      clearCertificate: true,
    });
    assertEqual(agentEditPayload.clearAuth, true);
    assertEqual(agentEditPayload.clearCertificate, true);
    assertEqual(agentEditPayload.keyPath, undefined);
    assertEqual(agentEditPayload.privateKey, undefined);

    const origFetch = globalThis.fetch;
    let postedBody = "";
    try {
      globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/hoxi/dialog/open-file" && (init?.method ?? "GET").toUpperCase() === "POST") {
          postedBody = String(init?.body ?? "");
          return makeJSONResponse({ path: "/Users/dev/.ssh/prod.pem", canceled: false });
        }
        return makeJSONResponse({ error: "unexpected" }, 404);
      }) as typeof fetch;

      const picked = await pickSSHKeyOrCertFile("ssh-key", "Select Key");
      assertEqual(picked.path, "/Users/dev/.ssh/prod.pem");
      assertEqual(picked.canceled, false);
      assertTrue(postedBody.includes(`"preset":"ssh-key"`));
    } finally {
      globalThis.fetch = origFetch;
    }
  });
});
