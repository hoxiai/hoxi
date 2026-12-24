// web/src/__tests__/orchestration-scope-check.test.ts
import { describe, it, assertDeepEqual, assertEqual, assertTrue } from "./test-harness";
import {
  inspectTasksLocalWorkspaceScope,
  parseConvoyScopeError,
  scopeIssuesFromNormalizeResponse,
  summarizeConvoyScopeIssues,
  setWorkspace,
} from "../store/workspace";

describe("orchestration scope precheck & structured errors", () => {
  it("flags only external absolute paths and relative escapes against configured workspace folders", () => {
    setWorkspace({
      rootDir: "/Users/dev/code/hoxi",
      savedWorkspaces: [
        {
          id: "ws_hoxi",
          name: "Hoxi",
          color: "#5EA0F7",
          createdAt: "2026-01-01T00:00:00Z",
          updatedAt: "2026-01-01T00:00:00Z",
          folders: [
            { id: "f1", path: "/Users/dev/code/hoxi", isPrimary: true, position: 0 },
            { id: "f2", path: "/Users/dev/code/hoxi-agent", isPrimary: false, position: 1 },
          ],
        },
      ],
    });

    const normal = inspectTasksLocalWorkspaceScope(
      [
        { id: "t1", directory: "web/src", targetPaths: ["web/src/App.tsx"] },
        { id: "t2", directory: "/Users/dev/code/hoxi-agent/agent", targetPaths: ["loop.go"] },
      ],
      "/Users/dev/code/hoxi"
    );
    assertEqual(normal.needsServerPreflight, false, "primary + configured additional folder need no preflight");
    assertEqual(normal.externalTaskIndices.size, 0, "no external task indices");

    const siblingAndOutside = inspectTasksLocalWorkspaceScope(
      [
        { id: "t1", directory: "" },
        { id: "t2", directory: "/Users/dev/code/hoxi-other" },
        { id: "t3", directory: "/Users/dev/code/billing" },
      ],
      "/Users/dev/code/hoxi"
    );
    assertEqual(siblingAndOutside.needsServerPreflight, true, "external and sibling-prefix paths trigger preflight");
    assertDeepEqual(
      Array.from(siblingAndOutside.externalTaskIndices).sort(),
      [1, 2],
      "marks sibling-prefix and external tasks"
    );

    const unattended = inspectTasksLocalWorkspaceScope(
      [{ id: "t1", directory: "/Users/dev/code/hoxi-agent" }],
      "/Users/dev/code/hoxi",
      { allowAdditionalFolders: false }
    );
    assertEqual(unattended.needsServerPreflight, true, "disabling additional folders triggers preflight");

    const relEscape = inspectTasksLocalWorkspaceScope(
      [{ id: "t1", directory: "../billing" }],
      "/Users/dev/code/hoxi"
    );
    assertEqual(relEscape.needsServerPreflight, true, "relative escape triggers preflight");
    assertEqual(relEscape.externalTaskIndices.size, 0, "relative escape is not treated as an external folder chip");
  });

  it("parses structured ScopeError HTTP responses and ignores unrelated errors", () => {
    const rawErr = new Error(
      'HTTP 400: {"error":"task \\"billing-1\\" targets \\"/Users/dev/code/billing\\", which is not in the current workspace","code":"outside_workspace","taskID":"billing-1","path":"/Users/dev/code/billing","suggestedRoot":"/Users/dev/code/billing","issues":[{"code":"outside_workspace","taskID":"billing-1","path":"/Users/dev/code/billing/internal","suggestedRoot":"/Users/dev/code/billing"}]}'
    );
    const parsed = parseConvoyScopeError(rawErr);
    assertTrue(Boolean(parsed), "structured HTTP 400 scope error is parsed");
    assertEqual(parsed!.code, "outside_workspace");
    assertEqual(parsed!.issues.length, 1);
    assertEqual(parsed!.issues[0].suggestedRoot, "/Users/dev/code/billing");

    assertEqual(parseConvoyScopeError(new Error('HTTP 400: {"error":"duplicate task id"}')), null);
    assertEqual(parseConvoyScopeError(new Error("Network offline")), null);
  });

  it("summarizes addable roots vs hard blocking issues cleanly", () => {
    const addable = summarizeConvoyScopeIssues([
      { code: "outside_workspace", taskID: "t1", path: "/code/billing/a", suggestedRoot: "/code/billing" },
      { code: "outside_workspace", taskID: "t2", path: "/code/billing/b", suggestedRoot: "/code/billing" },
      { code: "outside_workspace", taskID: "t3", path: "/code/storefront", suggestedRoot: "/code/storefront" },
    ]);
    assertTrue(Boolean(addable));
    assertEqual(addable!.primaryCode, "outside_workspace");
    assertEqual(addable!.canAddAndStart, true);
    assertEqual(addable!.canAddOnly, false);
    assertDeepEqual(addable!.addableRoots, ["/code/billing", "/code/storefront"]);

    const mixed = summarizeConvoyScopeIssues([
      { code: "outside_workspace", taskID: "t1", path: "/code/billing", suggestedRoot: "/code/billing" },
      { code: "forbidden_path", taskID: "t2", path: "/Users/dev/.ssh" },
    ]);
    assertTrue(Boolean(mixed));
    assertEqual(mixed!.primaryCode, "forbidden_path");
    assertEqual(mixed!.canAddAndStart, false, "mixed issues must not auto-start after add");
    assertEqual(mixed!.canAddOnly, true, "safe external folder remains addable");

    const fromNorm = scopeIssuesFromNormalizeResponse(
      [{ id: "t1", directory: "/code/billing" }, { id: "t2", directory: "web" }],
      {
        directory: "/code/hoxi",
        tasks: [
          {
            valid: false,
            directory: "/code/billing",
            errorCode: "outside_workspace",
            errorPath: "/code/billing",
            suggestedRoot: "/code/billing",
          },
          { valid: true, directory: "web" },
        ],
      }
    );
    assertEqual(fromNorm.length, 1);
    assertEqual(fromNorm[0].taskID, "t1");
    assertEqual(fromNorm[0].suggestedRoot, "/code/billing");
  });
});
