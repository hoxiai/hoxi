import exemptionCases from "../../../internal/runner/shellpolicy/testdata/high-risk-exemptions.cases.json";
import developmentCases from "../../../internal/runner/shellpolicy/testdata/development-command.cases.json";
import { parseDevelopmentCommand } from "../policy/development-command.js";
import { approvalStats } from "../store/approval-records";
import { developmentGrantOffer } from "../store/development-grants";
import {
  HIGH_RISK_EXEMPTIONS,
  classifyHighRiskRequest,
  isHighRiskExempted,
} from "../policy/high-risk-exemptions.js";
import { hoxiAPI, type ApprovalPolicy, type HighRiskExemption } from "../services/api";
import {
  activeHighRiskExemptions,
  approvalPolicy,
  clearHighRiskExemptions,
  configuredHighRiskExemptions,
  setApprovalMode,
  toggleHighRiskExemption,
} from "../store/approval-mode";
import { appSettings, setAppSettings } from "../store/settings";
import { assertDeepEqual, assertEqual, describe, it } from "./test-harness";

describe("high-risk command exemptions policy mirror", () => {
  it("only renders a matching runner offer, never locally authorizes a lexical match", () => {
    for (const c of developmentCases) {
      const parsed = parseDevelopmentCommand(c.command);
      assertDeepEqual(parsed, c.kind ? { kind: c.kind, executable: c.exe, action: c.action } : null, c.command);
      const offer = { ...parsed, id: "a".repeat(64), directory: "/repo" };
      const req = { id: "per_rnr_test", sessionID: "ses_1", directory: "/repo", permission: "bash", patterns: [c.command], always: [], metadata: { command: c.command, hoxiDevelopmentGrant: offer } };
      assertEqual(Boolean(developmentGrantOffer(req)), Boolean(c.kind));
      assertEqual(developmentGrantOffer({ ...req, directory: "/other" }), undefined);
      assertEqual(developmentGrantOffer({ ...req, id: "per_other" }), undefined);
      assertEqual(developmentGrantOffer({ ...req, metadata: { command: c.command } }), undefined);
      assertEqual(developmentGrantOffer({ ...req, metadata: { ...req.metadata, explicitAsk: true } }), undefined);
      assertEqual(developmentGrantOffer({ ...req, metadata: { ...req.metadata, hoxiApprovalOnceReason: "path_scope" } }), undefined);
    }
  });

  it("counts actual user decisions separately from grant reuse, timeouts and ordinary policy", () => {
    const rows = ["desktop", "lan", "timeout", "policy", "grant", "project_grant", "exemption"].map((source) => ({
      source, category: "project_sdk", decision: "once", requestID: "r", id: "a", timestamp: 1, sessionID: "s", permission: "bash", summary: "",
    }));
    assertDeepEqual(approvalStats(rows), { manual: 2, reused: 2, exempt: 1, top: [["project_sdk", 2]] });
  });

  it("matches shared high-risk-exemptions.cases.json fixture identically to Go", () => {
    const cases = exemptionCases as Array<{
      name: string;
      request: Record<string, unknown>;
      categories: HighRiskExemption[];
      nonExemptable: boolean;
    }>;
    assertEqual(cases.length > 0, true);
    for (const c of cases) {
      const got = classifyHighRiskRequest(c.request, { worktree: "/repo" });
      assertEqual(got.nonExemptable, c.nonExemptable, `${c.name} (nonExemptable)`);
      assertDeepEqual(got.categories, c.categories, `${c.name} (categories)`);

      if (c.nonExemptable) {
        assertEqual(
          isHighRiskExempted(
            c.request,
            { mode: "trusted", highRiskExemptions: [...HIGH_RISK_EXEMPTIONS] },
            { worktree: "/repo" }
          ),
          false,
          `${c.name} must never be exempted`
        );
      } else {
        assertEqual(
          isHighRiskExempted(
            c.request,
            { mode: "auto", highRiskExemptions: c.categories },
            { worktree: "/repo" }
          ),
          true,
          `${c.name} exempted in auto`
        );
        assertEqual(
          isHighRiskExempted(
            c.request,
            { mode: "trusted", highRiskExemptions: c.categories },
            { worktree: "/repo" }
          ),
          true,
          `${c.name} exempted in trusted`
        );
        assertEqual(
          isHighRiskExempted(
            c.request,
            { mode: "manual", highRiskExemptions: c.categories },
            { worktree: "/repo" }
          ),
          false,
          `${c.name} ignored in manual`
        );
        assertEqual(
          isHighRiskExempted(
            c.request,
            { mode: "unattended", highRiskExemptions: c.categories },
            { worktree: "/repo" }
          ),
          false,
          `${c.name} ignored in unattended`
        );
        for (let i = 0; i < c.categories.length; i++) {
          const partial = [...c.categories.slice(0, i), ...c.categories.slice(i + 1)];
          assertEqual(
            isHighRiskExempted(
              c.request,
              { mode: "trusted", highRiskExemptions: partial },
              { worktree: "/repo" }
            ),
            false,
            `${c.name} missing ${c.categories[i]}`
          );
        }
      }
    }
  });

  it("classifies benign restore/arithmetic/copy/hoxi-doc reads with zero high-risk categories", () => {
    const cleanRequests: Array<{ name: string; request: Record<string, unknown> }> = [
      { name: "git diff on restore path", request: { permission: "bash", patterns: ["git diff src/restore.go"], metadata: { command: "git diff src/restore.go" } } },
      { name: "arithmetic expansion and parameter default", request: { permission: "bash", patterns: ['N=1; echo $(( $N + 1 )); echo "${VAR:-$DEFAULT}"'], metadata: { command: 'N=1; echo $(( $N + 1 )); echo "${VAR:-$DEFAULT}"' } } },
      { name: "cp from .hoxi/skills read-only source", request: { permission: "bash", patterns: ["cp .hoxi/skills/foo/template.md ./out.md"], metadata: { command: "cp .hoxi/skills/foo/template.md ./out.md" } } },
      { name: "read project .hoxi/commands markdown", request: { permission: "read", patterns: ["/repo/.hoxi/commands/changelog.md"] } },
    ];
    for (const c of cleanRequests) {
      const got = classifyHighRiskRequest(c.request, { worktree: "/repo" });
      assertEqual(got.nonExemptable, false, `${c.name} (nonExemptable)`);
      assertDeepEqual(got.categories, [], `${c.name} (categories)`);
    }
  });
});

describe("high-risk exemption store actions", () => {
  it("toggles, canonicalizes, clears, and preserves exemptions across mode switches", async () => {
    const prevMode = appSettings.approvalMode;
    const origUpdatePolicy = hoxiAPI.updateApprovalPolicy;
    try {
      const puts: ApprovalPolicy[] = [];
      hoxiAPI.updateApprovalPolicy = async (policy) => {
        puts.push(policy);
        return { policy, exists: true };
      };

      await setApprovalMode("auto");
      await clearHighRiskExemptions();
      assertDeepEqual(configuredHighRiskExemptions(), []);
      assertDeepEqual(activeHighRiskExemptions(), []);

      await toggleHighRiskExemption("publish_deploy", true);
      await toggleHighRiskExemption("env_secrets", true);
      // Canonical order keeps env_secrets before publish_deploy.
      assertDeepEqual(configuredHighRiskExemptions(), ["env_secrets", "publish_deploy"]);
      assertDeepEqual(activeHighRiskExemptions(), ["env_secrets", "publish_deploy"]);

      // Switching to manual keeps configured selections on disk but deactivates them.
      await setApprovalMode("manual");
      assertDeepEqual(approvalPolicy().highRiskExemptions, ["env_secrets", "publish_deploy"]);
      assertDeepEqual(configuredHighRiskExemptions(), ["env_secrets", "publish_deploy"]);
      assertDeepEqual(activeHighRiskExemptions(), []);

      // Switching to trusted re-activates them.
      await setApprovalMode("trusted");
      assertDeepEqual(activeHighRiskExemptions(), ["env_secrets", "publish_deploy"]);

      // Disabling one item and clearing all removes the field cleanly.
      await toggleHighRiskExemption("env_secrets", false);
      assertDeepEqual(configuredHighRiskExemptions(), ["publish_deploy"]);
      await clearHighRiskExemptions();
      assertEqual(approvalPolicy().highRiskExemptions, undefined);
      assertDeepEqual(configuredHighRiskExemptions(), []);
    } finally {
      hoxiAPI.updateApprovalPolicy = origUpdatePolicy;
      setAppSettings("approvalMode", prevMode);
    }
  });
});
