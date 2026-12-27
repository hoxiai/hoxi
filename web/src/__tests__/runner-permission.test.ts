import { hoxiAPI, isRunnerPermissionID } from "../services/api";
import type { PermissionRequest } from "../services/sse-types";
import {
  classifyPatchLine,
  countPatchDiffStats,
  groupApprovalFilePaths,
} from "../components/approval/approval-helpers";
import {
  decidePermission,
  isDestructivePermissionRequest,
} from "../policy/permission-policy.js";
import { sessionGrantRefusal } from "../policy/opaque-command.js";
import { explainPermissionRequest } from "../policy/approval-reason.js";
import policyCases from "../../../internal/runner/shellpolicy/testdata/permission-policy.cases.json";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

type Call = { url: string; method: string; body: any };

function mockFetch(responses: (url: string) => { status: number; body: unknown }) {
  const calls: Call[] = [];
  const saved = globalThis.fetch;
  globalThis.fetch = (async (url: string, init?: RequestInit) => {
    calls.push({ url, method: init?.method || "GET", body: init?.body ? JSON.parse(String(init.body)) : undefined });
    const res = responses(url);
    return {
      ok: res.status >= 200 && res.status < 300,
      status: res.status,
      json: async () => res.body,
      text: async () => JSON.stringify(res.body),
    } as Response;
  }) as typeof fetch;
  return { calls, restore: () => { globalThis.fetch = saved; } };
}

const req = (id: string, sessionID: string): PermissionRequest => ({
  id, sessionID, permission: "bash", patterns: ["rm -rf build"], metadata: {}, always: [],
});

describe("Antigravity runner permission routing", () => {
  it("recognizes runner gate request IDs only", () => {
    assertTrue(isRunnerPermissionID("per_rnr_abc"));
    assertTrue(!isRunnerPermissionID("per_01JABC"));
    assertTrue(!isRunnerPermissionID(undefined));
  });

  it("sends runner replies to the unified permission endpoint with the steering note", async () => {
    const m = mockFetch(() => ({ status: 200, body: true }));
    try {
      await hoxiAPI.replyPermission("per_rnr_abc", "reject", "/project", "use pnpm instead");
      await hoxiAPI.replyPermission("per_rnr_def", "once", "/project");
      assertEqual(m.calls[0].url, "/api/hoxi/permission/per_rnr_abc/reply?directory=%2Fproject");
      assertEqual(m.calls[0].method, "POST");
      assertTrue(typeof m.calls[0].body.clientRequestId === "string" && m.calls[0].body.clientRequestId.startsWith("perm_"));
      assertTrue(typeof m.calls[1].body.clientRequestId === "string" && m.calls[1].body.clientRequestId.startsWith("perm_"));
      assertDeepEqual(m.calls[0].body, {
        reply: "reject",
        message: "use pnpm instead",
        clientRequestId: m.calls[0].body.clientRequestId,
      });
      assertDeepEqual(m.calls[1].body, {
        reply: "once",
        clientRequestId: m.calls[1].body.clientRequestId,
      });
    } finally { m.restore(); }
  });

  it("sends OpenCode replies through the unified permission endpoint", async () => {
    const m = mockFetch(() => ({ status: 200, body: true }));
    try {
      await hoxiAPI.replyPermission("per_01JABC", "always", "/project");
      assertEqual(m.calls[0].url, "/api/hoxi/permission/per_01JABC/reply?directory=%2Fproject");
      assertTrue(typeof m.calls[0].body.clientRequestId === "string" && m.calls[0].body.clientRequestId.startsWith("perm_"));
      assertDeepEqual(m.calls[0].body, {
        reply: "always",
        clientRequestId: m.calls[0].body.clientRequestId,
      });
    } finally { m.restore(); }
  });

  it("fetches pending permissions from the unified backend endpoint", async () => {
    const m = mockFetch(() => ({
      status: 200,
      body: [req("per_engine", "ses_oc"), req("per_rnr_1", "ses_agy_1")],
    }));
    try {
      const merged = await hoxiAPI.listPermissions("/project");
      assertDeepEqual(merged.map((p) => p.id), ["per_engine", "per_rnr_1"]);
      assertEqual(m.calls.length, 1);
      assertEqual(m.calls[0].url, "/api/hoxi/permission?directory=%2Fproject");
    } finally { m.restore(); }
  });

  it("lists and revokes session grants and queries/clears the approval audit log", async () => {
    const m = mockFetch((url) => {
      if (url.startsWith("/api/hoxi/permission/grants")) {
        return {
          status: 200,
          body: {
            revoked: 1,
            grants: [
              {
                id: "gr_1",
                sessionID: "ses_1",
                kind: "bash",
                tool: "bash",
                pattern: "npm install",
                scope: "session_memory",
                source: "desktop",
                createdAt: 1000,
              },
            ],
          },
        };
      }
      return {
        status: 200,
        body: {
          entries: [
            {
              id: "aud_1",
              timestamp: 1000,
              requestID: "per_rnr_1",
              sessionID: "ses_1",
              permission: "bash",
              summary: "npm install",
              decision: "always",
              source: "desktop",
            },
          ],
        },
      };
    });
    try {
      const grants = await hoxiAPI.listApprovalGrants({ sessionID: "ses_1" });
      assertEqual(grants.length, 1);
      assertEqual(grants[0].id, "gr_1");
      assertEqual(m.calls[0].url, "/api/hoxi/permission/grants?sessionID=ses_1");

      const revoked = await hoxiAPI.revokeApprovalGrants({ id: "gr_1" });
      assertEqual(revoked.revoked, 1);
      assertEqual(m.calls[1].url, "/api/hoxi/permission/grants?id=gr_1");
      assertEqual(m.calls[1].method, "DELETE");

      const audit = await hoxiAPI.listApprovalAudit({ limit: 50 });
      assertEqual(audit.length, 1);
      assertEqual(audit[0].id, "aud_1");
      assertEqual(m.calls[2].url, "/api/hoxi/permission/audit?limit=50");

      await hoxiAPI.clearApprovalAudit();
      assertEqual(m.calls[3].url, "/api/hoxi/permission/audit");
      assertEqual(m.calls[3].method, "DELETE");
    } finally {
      m.restore();
    }
  });
});

// internal/runner/permission_policy_test.go runs the same fixture against the Go port.
describe("permission policy shared fixture", () => {
  const cases: Array<{ command: string; decision: string; destructive: boolean; sessionGrant?: boolean; worktree?: string }> = policyCases;
  it("matches every Go/JS parity case", () => {
    assertTrue(policyCases.length >= 20, "fixture unexpectedly small");
    for (const c of cases) {
      const input = { permission: "bash", patterns: c.command ? [c.command] : [] };
      assertEqual(decidePermission(input, { worktree: c.worktree }), c.decision, c.command);
      assertEqual(isDestructivePermissionRequest(input), c.destructive, c.command);
      if (c.sessionGrant !== undefined) {
        // A runner request carries the whole command in metadata.command.
        const runner = { permission: "bash", patterns: [c.command], metadata: { command: c.command } };
        assertEqual(sessionGrantRefusal(runner) === "", c.sessionGrant, `session grant: ${c.command}`);
      }
    }
  });

  it("judges commands wrapped by the Hoxi sandbox plugin by their inner command", () => {
    const quote = (v: string) => `'${v.replaceAll("'", `'\\''`)}'`;
    const wrap = (c: string) =>
      `${quote("/usr/bin/sandbox-exec")} -f ${quote("/tmp/p.sb")} -- /bin/sh -c ${quote(c)}`;
    for (const c of cases) {
      if (!c.command) continue;
      const input = { permission: "bash", patterns: [wrap(c.command)] };
      assertEqual(decidePermission(input, { worktree: c.worktree }), c.decision, `sandboxed ${c.command}`);
      assertEqual(isDestructivePermissionRequest(input), c.destructive, `sandboxed ${c.command}`);
    }
  });

  it("explains SSH hoxiGrantClasses, productionSSH, and explicitAsk reasons accurately", () => {
    const sshHostRealKey = explainPermissionRequest({
      permission: "bash",
      patterns: ["ssh root@203.0.113.57 'uptime'"],
      metadata: {
        command: "ssh root@203.0.113.57 'uptime'",
        hoxiGrantClasses: ["ssh:203.0.113.57"],
      },
    });
    assertEqual(sshHostRealKey.code, "remote_ssh");
    assertEqual(sshHostRealKey.detail, "203.0.113.57");

    const sshDataProfile = explainPermissionRequest({
      permission: "tool",
      patterns: ["hoxi_data"],
      metadata: {
        tool: "hoxi_data",
        args: JSON.stringify({ action: "ssh_exec", profile: "staging-1", command: "uptime" }),
        hoxiGrantClasses: ["ssh-profile:staging-1"],
      },
    });
    assertEqual(sshDataProfile.code, "remote_ssh");
    assertEqual(sshDataProfile.severity, "danger");
    assertEqual(sshDataProfile.detail, "staging-1");

    const prodSSH = explainPermissionRequest({
      permission: "tool",
      patterns: ["hoxi_data"],
      metadata: {
        tool: "hoxi_data",
        productionSSH: true,
        explicitAsk: true,
        args: JSON.stringify({ action: "test", profile: "prod-edge" }),
      },
    });
    assertEqual(prodSSH.code, "production_ssh");
    assertEqual(prodSSH.severity, "danger");
    assertEqual(prodSSH.detail, "prod-edge");

    const explicitAskCmd = explainPermissionRequest({
      permission: "bash",
      patterns: ["git status"],
      metadata: { command: "git status", explicitAsk: true },
    });
    assertEqual(explicitAskCmd.code, "explicit_project_rule");
    assertEqual(explicitAskCmd.severity, "warn");
  });

  it("groups approval file paths by shared parent directory and counts patch diff stats", () => {
    const grouped = groupApprovalFilePaths([
      "/Users/hugh/code/hoxi/shopark/plugins/app/Wechat/Service/Payment/AutoChargeService.php",
      "/Users/hugh/code/hoxi/shopark/plugins/app/Wechat/Tests/AutoChargeTest.php",
      "/Users/hugh/code/hoxi/shopark/plugins/app/Wechat/CONTRACTS.md",
    ]);
    assertEqual(grouped.commonDir, "/Users/hugh/code/hoxi/shopark/plugins/app/Wechat");
    assertDeepEqual(
      grouped.items.map((item) => [item.fileName, item.subDir]),
      [
        ["AutoChargeService.php", "Service/Payment"],
        ["AutoChargeTest.php", "Tests"],
        ["CONTRACTS.md", ""],
      ]
    );

    const disjoint = groupApprovalFilePaths(["/repo/src/a.ts", "/etc/hosts"]);
    assertEqual(disjoint.commonDir, "");
    assertDeepEqual(
      disjoint.items.map((item) => [item.fileName, item.subDir]),
      [
        ["a.ts", "/repo/src"],
        ["hosts", "/etc"],
      ]
    );

    const windows = groupApprovalFilePaths([
      "C:\\Users\\dev\\proj\\src\\a.ts",
      "C:\\Users\\dev\\proj\\tests\\b.ts",
    ]);
    assertEqual(windows.commonDir, "C:\\Users\\dev\\proj");
    assertDeepEqual(
      windows.items.map((item) => [item.fileName, item.subDir]),
      [
        ["a.ts", "src"],
        ["b.ts", "tests"],
      ]
    );

    const bare = groupApprovalFilePaths(["Makefile"]);
    assertEqual(bare.commonDir, "");
    assertDeepEqual(bare.items, [{ fullPath: "Makefile", fileName: "Makefile", subDir: "" }]);

    const patch = [
      "*** Begin Patch",
      "*** Update File: Service/Payment/AutoChargeService.php",
      "@@ function charge()",
      "--- a/old",
      "+++ b/new",
      " unchanged",
      "-oldLine();",
      "+newLine();",
      "+extraLine();",
      "*** End Patch",
    ].join("\n");
    assertDeepEqual(countPatchDiffStats(patch), { additions: 2, deletions: 1 });
    assertEqual(classifyPatchLine("*** Update File: a.php"), "file");
    assertEqual(classifyPatchLine("*** Begin Patch"), "meta");
    assertEqual(classifyPatchLine("@@ function charge()"), "hunk");
    assertEqual(classifyPatchLine("+newLine();"), "add");
    assertEqual(classifyPatchLine("-oldLine();"), "del");
    assertEqual(classifyPatchLine(" unchanged"), "context");
  });
});
