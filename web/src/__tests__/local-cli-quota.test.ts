import { hoxiAPI, type LocalCLIQuotaSnapshot } from "../services/api";
import {
  isLocalQuotaLoading,
  loadLocalCLIQuota,
  localQuotaForProvider,
  localQuotaTools,
  localQuotaWindows,
  quotaGroupsForModel,
} from "../store/local-cli-quota";
import { setWorkspace, workspace } from "../store/workspace-state";
import { assertDeepEqual, assertEqual, describe, it } from "./test-harness";

describe("local CLI quota", () => {
  it("separates Antigravity groups, an exhausted window, an expired window and missing data", () => {
    const now = Date.now();
    const q: LocalCLIQuotaSnapshot = {
      groups: [
        { family: "3p", primary: { remainingPercent: 0, resetsAt: now + 1 } },
        { family: "gemini", primary: { remainingPercent: 80, resetsAt: now }, secondary: { remainingPercent: 15.5 } },
      ],
    };
    const visible = (modelID?: string) => quotaGroupsForModel(q, modelID)
      .flatMap((g) => localQuotaWindows(g, now)).map((w) => w.remainingPercent);
    assertDeepEqual(visible(), [0, 15.5]);
    assertDeepEqual(visible("gemini-4-carbon-medium"), [15.5]);
    assertDeepEqual(visible("claude-opus-5-5-high"), [0]);
    assertDeepEqual(visible("gpt-oss-120b"), [0]);
    assertDeepEqual(visible("other"), []);
    assertDeepEqual(localQuotaWindows({ weeklyTokens: 500, primary: { usedPercent: 10 } }, now), []);
  });

  it("coalesces requests, respects account and provider boundaries and clears failed readings", async () => {
    const original = hoxiAPI.getLocalCLIQuota;
    const providers = [...workspace.providers];
    const hoxiProviders = { ...workspace.hoxiProviders };
    let calls = 0;
    try {
      setWorkspace({
        hoxiProviders: { openai: { options: { codexDirect: true } } },
        providers: [
          { id: "codex", source: "custom", name: "custom", models: {} },
          { id: "antigravity", source: "runner", name: "local", models: {} },
          { id: "gemini-cli", source: "runner", name: "local", models: {} },
        ],
      });
      assertDeepEqual(localQuotaTools(["codex", "google", "anthropic", "codex-cli", "gemini-antigravity"]), []);
      assertDeepEqual(localQuotaTools(["antigravity", "gemini-cli", "openai"]), ["gemini-antigravity", "codex-cli"]);
      hoxiAPI.getLocalCLIQuota = async () => {
        calls++;
        return { quota: { source: "cli", primary: { windowMinutes: 300, remainingPercent: 63 } } };
      };
      const one = loadLocalCLIQuota("codex-cli", true);
      assertEqual(isLocalQuotaLoading("codex-cli"), true);
      await Promise.all([one, loadLocalCLIQuota("codex-cli", true)]);
      await loadLocalCLIQuota("codex-cli");
      assertEqual(isLocalQuotaLoading("codex-cli"), false);
      assertEqual(calls, 1);
      assertEqual(localQuotaForProvider("openai"), undefined);
      assertEqual(localQuotaForProvider("codex-cli"), undefined);
      assertEqual(localQuotaForProvider("codex", "codex-cli")?.primary?.remainingPercent, 63);
      await loadLocalCLIQuota("gemini-antigravity", true);
      assertEqual(localQuotaForProvider("google"), undefined);
      assertEqual(localQuotaForProvider("gemini-cli"), undefined);
      hoxiAPI.getLocalCLIQuota = async () => { throw new Error("offline"); };
      await loadLocalCLIQuota("codex-cli", true);
      await loadLocalCLIQuota("gemini-antigravity", true);
      assertEqual(localQuotaForProvider("codex", "codex-cli"), undefined);
      assertEqual(localQuotaForProvider("antigravity"), undefined);
    } finally {
      hoxiAPI.getLocalCLIQuota = original;
      setWorkspace({ providers, hoxiProviders });
    }
  });
});
