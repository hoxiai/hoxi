import { cloudflaredAPI, type CloudflaredStatus } from "../services/cloudflared";
import { pairingAPI } from "../services/pairing";
import { remoteTunnelAPI, type RemoteTunnelStatus } from "../services/remote-tunnel";
import {
  cloudflared,
  disableCloudflared,
  enableCloudflared,
  loadCloudflaredStatus,
  setCloudflared,
} from "../store/cloudflared";
import {
  cancelRemoteTunnel,
  loadRemoteTunnelStatus,
  localizeTunnelError,
  pairRemoteTunnel,
  remoteTunnel,
  requestRemoteTunnel,
  setRemoteTunnel,
  validateControllerUrl,
} from "../store/remote-tunnel";
import { t } from "../i18n";
import { assertEqual, assertTrue, describe, it } from "./test-harness";

function reset() {
  setCloudflared({ status: { enabled: false, state: "disabled", hasToken: false }, loaded: false, busy: false, error: "" });
}

const onlineStatus: CloudflaredStatus = {
  enabled: true,
  state: "online",
  hostname: "abc123.node.hoxi.ai",
  binary: "/usr/local/bin/cloudflared",
  hasToken: true,
  ingressUrl: "http://127.0.0.1:5418",
};

describe("cloudflare tunnel connector", () => {
  it("loads the connector status", async () => {
    const api = { ...cloudflaredAPI };
    try {
      cloudflaredAPI.getStatus = async () => onlineStatus;
      await loadCloudflaredStatus();
      assertEqual(cloudflared.loaded, true);
      assertEqual(cloudflared.status.state, "online");
      assertEqual(cloudflared.status.hasToken, true);
      assertEqual(cloudflared.status.ingressUrl, "http://127.0.0.1:5418");
    } finally {
      Object.assign(cloudflaredAPI, api);
      reset();
    }
  });

  it("enables the connector and never stores the token in the status", async () => {
    const api = { ...cloudflaredAPI };
    try {
      let sentToken = "";
      cloudflaredAPI.enable = async (token, hostname) => {
        sentToken = token;
        return { ...onlineStatus, hostname };
      };
      const ok = await enableCloudflared("cf-connector-token", "abc123.node.hoxi.ai");
      assertEqual(ok, true);
      assertEqual(sentToken, "cf-connector-token");
      assertEqual(cloudflared.status.enabled, true);
      assertTrue(
        !JSON.stringify(cloudflared.status).includes("cf-connector-token"),
        "status must not echo the connector token",
      );
    } finally {
      Object.assign(cloudflaredAPI, api);
      reset();
    }
  });

  it("disables the connector and allows 1-click re-enable with a saved token", async () => {
    const api = { ...cloudflaredAPI };
    try {
      setCloudflared("status", { ...onlineStatus, hasSavedToken: true });
      cloudflaredAPI.disable = async () => ({
        enabled: false,
        state: "disabled",
        hostname: "abc123.node.hoxi.ai",
        hasToken: true,
        hasSavedToken: true,
      });
      await disableCloudflared();
      assertEqual(cloudflared.status.enabled, false);
      assertEqual(cloudflared.status.state, "disabled");
      assertEqual(cloudflared.status.hasSavedToken, true);

      let sentToken: string | undefined;
      let sentHostname: string | undefined;
      cloudflaredAPI.enable = async (token, hostname) => {
        sentToken = token;
        sentHostname = hostname;
        return { ...onlineStatus, hasSavedToken: true, hostname };
      };
      const ok = await enableCloudflared("", cloudflared.status.hostname || "");
      assertEqual(ok, true);
      assertEqual(sentToken, "");
      assertEqual(sentHostname, "abc123.node.hoxi.ai");
      assertEqual(cloudflared.status.enabled, true);
      assertEqual(cloudflared.status.hasSavedToken, true);
    } finally {
      Object.assign(cloudflaredAPI, api);
      reset();
    }
  });

  it("surfaces an enable error", async () => {
    const api = { ...cloudflaredAPI };
    try {
      cloudflaredAPI.enable = async () => {
        throw new Error("HTTP 400: boom");
      };
      const ok = await enableCloudflared("x", "");
      assertEqual(ok, false);
      assertTrue(cloudflared.error.length > 0, "error should be set");
    } finally {
      Object.assign(cloudflaredAPI, api);
      reset();
    }
  });

  it("ignores stale status polls across enable/disable and refreshes LAN pairing QR", async () => {
    const cfApi = { ...cloudflaredAPI };
    const pairApi = { ...pairingAPI };
    let resolveStalePoll!: (s: CloudflaredStatus) => void;
    let pairingRefreshCount = 0;
    try {
      pairingAPI.getCode = async () => {
        pairingRefreshCount++;
        return {
          url: "http://192.168.1.20:5417",
          token: "a".repeat(64),
          type: "hoxi",
          entrance: "",
          host: "192.168.1.20",
          port: 5417,
          hostname: "Studio",
          relay: "https://abc123.node.hoxi.ai",
          available: true,
          qrPng: "data:image/png;base64,AAAA",
        };
      };
      cloudflaredAPI.getStatus = () => new Promise<CloudflaredStatus>((r) => { resolveStalePoll = r; });
      cloudflaredAPI.enable = async (_token, hostname) => ({ ...onlineStatus, hostname });

      const stalePoll = loadCloudflaredStatus();
      const ok = await enableCloudflared("tok", "abc123.node.hoxi.ai");
      assertEqual(ok, true);
      assertEqual(cloudflared.status.enabled, true);
      assertTrue(pairingRefreshCount >= 1, "enabling cloudflared must refresh pairing QR");

      resolveStalePoll({ enabled: false, state: "disabled", hasToken: false });
      await stalePoll;
      assertEqual(cloudflared.status.enabled, true, "stale poll must not overwrite post-enable status");
    } finally {
      Object.assign(cloudflaredAPI, cfApi);
      Object.assign(pairingAPI, pairApi);
      reset();
    }
  });

  it("guards remoteTunnel mutations against stale polls and concurrent cancel", async () => {
    const rtApi = { ...remoteTunnelAPI };
    let resolveStalePoll!: (s: RemoteTunnelStatus) => void;
    try {
      remoteTunnelAPI.getStatus = () => new Promise<RemoteTunnelStatus>((r) => { resolveStalePoll = r; });
      remoteTunnelAPI.requestPair = async () => ({
        enabled: false,
        state: "connecting",
        controllerUrl: "https://panel.example.com",
        pending: { requestId: "r1", userCode: "ABCD-1234", expiresAt: "2099-01-01T00:00:00Z", state: "waiting" },
      });

      const stalePoll = loadRemoteTunnelStatus();
      const ok = await requestRemoteTunnel({ controllerUrl: "https://panel.example.com", name: "Mac" });
      assertEqual(ok, true);
      assertEqual(remoteTunnel.status.pending?.state, "waiting");

      resolveStalePoll({ enabled: false, state: "disabled" });
      await stalePoll;
      assertEqual(remoteTunnel.status.pending?.state, "waiting", "stale poll must not overwrite pending pair");

      let cancelCalls = 0;
      remoteTunnelAPI.cancelPair = async () => {
        cancelCalls++;
        return { enabled: false, state: "disabled" };
      };
      setRemoteTunnel("busy", true);
      await cancelRemoteTunnel();
      assertEqual(cancelCalls, 0, "cancelRemoteTunnel must be guarded while busy");
      setRemoteTunnel("busy", false);
      await cancelRemoteTunnel();
      assertEqual(cancelCalls, 1);
      assertEqual(remoteTunnel.status.state, "disabled");
    } finally {
      Object.assign(remoteTunnelAPI, rtApi);
      setRemoteTunnel({ status: { enabled: false, state: "disabled" }, loaded: false, busy: false, error: "" });
    }
  });

  it("validates GoPanel controller URLs and localizes HTTPS requirement errors", async () => {
    assertEqual(validateControllerUrl("http://192.168.1.10:8080"), t("remoteTunnel.errHttpsRequired"));
    assertEqual(validateControllerUrl("http://panel.example.com"), t("remoteTunnel.errHttpsRequired"));
    assertEqual(validateControllerUrl("panel.example.com"), t("remoteTunnel.errScheme"));
    assertEqual(validateControllerUrl("ftp://panel.example.com"), t("remoteTunnel.errScheme"));
    assertEqual(validateControllerUrl("https://panel.example.com:8080"), null);
    assertEqual(validateControllerUrl("http://localhost:8080"), null);
    assertEqual(validateControllerUrl("http://127.0.0.1:8080"), null);

    assertEqual(localizeTunnelError("public GoPanel must use HTTPS", "fallback"), t("remoteTunnel.errHttpsRequired"));
    assertEqual(localizeTunnelError("GoPanel URL must start with https://", "fallback"), t("remoteTunnel.errScheme"));
    assertEqual(localizeTunnelError("GoPanel URL is invalid", "fallback"), t("remoteTunnel.errInvalidUrl"));
    assertEqual(localizeTunnelError("pairing code must be the 32-character code issued by GoPanel", "fallback"), t("remoteTunnel.errCodeInvalid"));
    assertEqual(localizeTunnelError("connect GoPanel: connection refused", "fallback"), t("remoteTunnel.errConnectFailed", { reason: "connection refused" }));

    const ok = await requestRemoteTunnel({ controllerUrl: "http://192.168.1.10:8080", name: "Mac" });
    assertEqual(ok, false);
    assertEqual(remoteTunnel.error, t("remoteTunnel.errHttpsRequired"));

    const pairOk = await pairRemoteTunnel({ controllerUrl: "http://192.168.1.10:8080", code: "abc", name: "Mac" });
    assertEqual(pairOk, false);
    assertEqual(remoteTunnel.error, t("remoteTunnel.errHttpsRequired"));
  });
});