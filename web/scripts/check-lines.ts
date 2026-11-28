// web/scripts/check-lines.ts
import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import type tsType from "typescript";

const ts = createRequire(path.resolve(process.cwd(), "package.json"))("typescript") as typeof tsType;

const MAX_LINES = 800;

// Static SVG icon lookup tables and generated l10n tables explicitly exempted by AGENTS.md Rule #1
const EXEMPT_SUFFIXES = [
  "web/src/components/icons/file-icons/types.ts",
  "web/src/components/icons/file-icons/icon-maps.ts",
];

// Read-only services/ calls permitted directly in components/ (all writes must go through store/).
const COMPONENT_SERVICE_READONLY_ALLOWLIST: Record<
  string,
  { allowed: string[]; reason: string }
> = {
  "web/src/components/handoff/ExternalHandoffModal.tsx": {
    allowed: [
      "hoxiAPI.getExternalSessionPreview",
      "hoxiAPI.listExternalSessions",
      "hoxiAPI.getLocalCLIStatus",
    ],
    reason: "Read-only external CLI session discovery and preview before handoff import",
  },
  "web/src/components/inspector/FileTreeNodes.tsx": {
    allowed: ["hoxiAPI.listFiles"],
    reason: "Read-only lazy directory listing when expanding file tree nodes",
  },
  "web/src/components/inspector/FileTreeView.tsx": {
    allowed: ["hoxiAPI.listFiles", "hoxiAPI.findFiles", "hoxiAPI.readFileContent"],
    reason: "Read-only workspace file tree browsing, search, and file preview content loading",
  },
  "web/src/components/inspector/PullRequestBadge.tsx": {
    allowed: ["fetchPullRequest"],
    reason: "Read-only GitHub/GitLab pull request status badge lookup",
  },
  "web/src/components/inspector/PullRequestIssuesButton.tsx": {
    allowed: ["fetchPullRequestDetail"],
    reason: "Read-only GitHub/GitLab pull request review thread and check details lookup",
  },
  "web/src/components/inspector/pierre-diff-parts.tsx": {
    allowed: ["hoxiAPI.getWorktreeFileDiff"],
    reason: "Read-only on-demand full file diff fetch when expanding a file in the diff viewer",
  },
  "web/src/components/layout/CommandPalette.tsx": {
    allowed: ["hoxiAPI.searchFiles"],
    reason: "Read-only fuzzy file search for the command palette",
  },
  "web/src/components/layout/SessionNavItem.tsx": {
    allowed: ["fetchPullRequests"],
    reason: "Read-only branch pull request badge lookup for sidebar session items",
  },
  "web/src/components/layout/WorkspaceModal.tsx": {
    allowed: ["hoxiAPI.openDirectoryDialog"],
    reason: "Read-only native OS folder picker dialog returning a selected directory path",
  },
  "web/src/components/models/CustomEndpointTab.tsx": {
    allowed: ["hoxiAPI.fetchCustomProviderModels"],
    reason: "Read-only /v1/models discovery probe for populating the custom provider form draft",
  },
  "web/src/components/terminal/WebGLTerminal.tsx": {
    allowed: ["getGatewayToken"],
    reason: "Read-only gateway auth token accessor for constructing the PTY WebSocket URL",
  },
  "web/src/components/timeline/Composer.tsx": {
    allowed: ["hoxiAPI.openDirectoryDialog", "hoxiAPI.enhancePrompt"],
    reason:
      "Read-only native folder picker dialog and stateless prompt enhancement returning text for composer input",
  },
  "web/src/components/timeline/composer-autocomplete.ts": {
    allowed: [
      "hoxiAPI.listCommands",
      "hoxiAPI.findFiles",
      "hoxiAPI.listFiles",
      "skillsAPI.fetchSkillsList",
    ],
    reason: "Read-only slash command, skill, and @file autocomplete candidate queries",
  },
  "web/src/components/timeline/composer-hooks.ts": {
    allowed: ["hoxiAPI.readClipboardImages"],
    reason: "Read-only native clipboard image reader for Cmd+V paste in the composer",
  },
};

function extractRuntimeServiceUsage(
  file: string,
  content: string
): {
  hasRuntimeImportStmt: boolean;
  usedMembers: Set<string>;
} {
  const kind = file.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS;
  const sf = ts.createSourceFile(file, content, ts.ScriptTarget.Latest, true, kind);
  let hasRuntimeImportStmt = false;
  const runtimeSymbols = new Set<string>();

  for (const stmt of sf.statements) {
    if (!ts.isImportDeclaration(stmt) || !ts.isStringLiteral(stmt.moduleSpecifier)) continue;
    const spec = stmt.moduleSpecifier.text;
    if (!spec.includes("/services/")) continue;
    const clause = stmt.importClause;
    if (!clause) {
      hasRuntimeImportStmt = true;
      continue;
    }
    if (clause.isTypeOnly) continue;
    if (clause.name) {
      hasRuntimeImportStmt = true;
      runtimeSymbols.add(clause.name.text);
    }
    const bindings = clause.namedBindings;
    if (!bindings) continue;
    if (ts.isNamespaceImport(bindings)) {
      hasRuntimeImportStmt = true;
      runtimeSymbols.add(bindings.name.text);
    } else if (ts.isNamedImports(bindings)) {
      for (const el of bindings.elements) {
        if (!el.isTypeOnly) {
          hasRuntimeImportStmt = true;
          runtimeSymbols.add(el.name.text);
        }
      }
    }
  }

  const usedMembers = new Set<string>();
  if (runtimeSymbols.size > 0) {
    const visit = (node: ts.Node) => {
      if (ts.isImportDeclaration(node) || ts.isTypeNode(node)) return;
      if (ts.isIdentifier(node) && runtimeSymbols.has(node.text)) {
        const parent = node.parent;
        if (ts.isPropertyAccessExpression(parent) && parent.name === node) {
          return;
        }
        if (ts.isPropertyAccessExpression(parent) && parent.expression === node) {
          usedMembers.add(`${node.text}.${parent.name.text}`);
          return;
        }
        usedMembers.add(node.text);
        return;
      }
      ts.forEachChild(node, visit);
    };
    ts.forEachChild(sf, visit);
  }

  return { hasRuntimeImportStmt, usedMembers };
}

const IGNORE_DIRS = new Set([
  ".git",
  ".hoxi",
  ".claude",
  "client",
  "site",
  ".dart_tool",
  ".pub-cache",
  "node_modules",
  ".pnpm-store",
  "vendor",
  "dist",
  "build",
  "wailsjs",
  "Pods",
  "DerivedData",
  "ephemeral",
  "go-build",
  "go-build-cache",
  ".gocache",
  ".gomodcache",
]);

interface OptionalWorkLintConfig {
  caps?: Record<string, number>;
  allowHostImportPrefix?: string;
  forbiddenInternalSubpackages?: string[];
}

function loadOptionalWorkLintConfig(root: string): OptionalWorkLintConfig {
  const cfgPath = path.join(root, "work/line-caps.json");
  if (!fs.existsSync(cfgPath)) return {};
  try {
    return JSON.parse(fs.readFileSync(cfgPath, "utf8")) as OptionalWorkLintConfig;
  } catch {
    return {};
  }
}

const GO_BASE_PACKAGES = new Set([
  "agentcli",
  "agyhook",
  "buildinfo",
  "canonical",
  "claudeconfig",
  "dataprofiles",
  "diagnostics",
  "hoxipaths",
  "hoxiconfig",
  "llm",
  "notify",
  "opencode/ocapi",
  "opencode/ocstate",
  "osopen",
  "reclaim",
  "runner/sessionstore",
  "runner/taskledger",
  "runner/turnstream",
  "sqlitecli",
  "statusbar",
  "subproc",
  "testutil/execstub",
  "textindex",
]);

const GO_ALLOWED_DOMAIN_IMPORTS: Record<string, string[]> = {
  opencode: ["sandbox"],
  provider: ["skills"],
  runner: ["attachment", "runner/memstore", "runner/procgroup", "runner/shellpolicy", "sandbox", "worktree"],
  "runner/memstore": ["worktree"],
  "runner/procgroup": ["runner/shellpolicy"],
  "runner/shellpolicy": ["sandbox", "worktree"],
  telemetry: ["auth"],
};

const SOURCE_EXT = /\.(go|ts|tsx|js|m)$/;

function walkRepo(dir: string): string[] {
  let results: string[] = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    if (IGNORE_DIRS.has(entry.name)) continue;
    const fullPath = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      results = results.concat(walkRepo(fullPath));
    } else if (SOURCE_EXT.test(entry.name)) {
      results.push(fullPath);
    }
  }
  return results;
}

const repoRoot = fs.existsSync("./src") ? path.resolve("..") : path.resolve(".");
const optionalWorkCfg = loadOptionalWorkLintConfig(repoRoot);
const optionalWorkCaps = optionalWorkCfg.caps ?? {};
const optionalWorkHostPrefix = optionalWorkCfg.allowHostImportPrefix ?? "";
const optionalWorkForbiddenPkgs = ["gateway", "app", "cli", ...(optionalWorkCfg.forbiddenInternalSubpackages ?? [])];
const optionalWorkForbiddenRe = new RegExp(
  `"github\\.com/hoxiai/hoxi/internal/(?:${optionalWorkForbiddenPkgs.join("|")})"`
);
const files = walkRepo(repoRoot);

let violations = 0;
const seenAllowlistFiles = new Set<string>();

for (const file of files) {
  const rel = path.relative(repoRoot, file).replace(/\\/g, "/");
  if (EXEMPT_SUFFIXES.some((s) => rel.endsWith(s))) continue;

  const content = fs.readFileSync(file, "utf8");
  const lineCount = content.endsWith("\n")
    ? content.split("\n").length - 1
    : content.split("\n").length;

  const lineCap = optionalWorkCaps[rel] ?? MAX_LINES;
  if (lineCount > lineCap) {
    console.error(`  ✗ [${lineCap}-line limit] ${rel}: ${lineCount} lines (max ${lineCap})`);
    violations++;
  }

  const baseName = path.basename(rel);
  if (/^zz_scratch_/.test(baseName)) {
    console.error(
      `  ✗ [scratch file violation] ${rel} must be converted to a permanent regression test or removed before finishing.`
    );
    violations++;
  }

  // Enforce unidirectional frontend layering & naming: components -> store -> (services | policy)
  if (rel.startsWith("web/src/policy/")) {
    if (!/^[a-z0-9-]+\.(?:js|ts)$/.test(baseName)) {
      console.error(`  ✗ [naming violation] ${rel} must use lowercase kebab-case.(js|ts) filename.`);
      violations++;
    }
    const badImport = content.match(/(?:from\s+|import\s*\(\s*)["'][^"']*\/(?:services|store|components)(?:\/|["'])/);
    if (badImport) {
      console.error(`  ✗ [layering violation] ${rel} must stay pure and must not import from services/, store/, or components/ (${badImport[0]}).`);
      violations++;
    }
    if (/\blocalStorage\b|\bEvents(?:On|Off)\s*\(|\bwindow\b[^\n]*\.runtime\b/.test(content)) {
      console.error(`  ✗ [layering violation] ${rel} must stay pure and must not access localStorage or Wails window.runtime.`);
      violations++;
    }
  } else if (rel.startsWith("web/src/services/")) {
    if (!/^[a-z0-9-]+\.ts$/.test(baseName)) {
      console.error(`  ✗ [naming violation] ${rel} must use lowercase kebab-case.ts filename.`);
      violations++;
    }
    const badImport = content.match(/(?:from\s+|import\s*\(\s*)["'][^"']*\/(?:store|components)(?:\/|["'])/);
    if (badImport) {
      console.error(`  ✗ [layering violation] ${rel} must not import from store/ or components/ (${badImport[0]}). Move state/UI logic to web/src/store/ or web/src/components/.`);
      violations++;
    }
    if (/["'`]\/(?:session|event|permission|project|pty|agent|command|lsp)(?:[/"'`?]|$)/.test(content)) {
      console.error(`  ✗ [gateway plane violation] ${rel} must not call raw upstream paths ('/session', '/event', '/permission', '/project', '/pty', '/agent', '/command', '/lsp'); route through '/api/hoxi/*'.`);
      violations++;
    }
  } else if (rel.startsWith("web/src/store/")) {
    if (!/^[a-z0-9-]+\.ts$/.test(baseName)) {
      console.error(`  ✗ [naming violation] ${rel} must use lowercase kebab-case.ts filename.`);
      violations++;
    }
    const badImport = content.match(/(?:from\s+|import\s*\(\s*)["'][^"']*\/components(?:\/|["'])/);
    if (badImport) {
      console.error(`  ✗ [layering violation] ${rel} must not import from components/ (${badImport[0]}). Move pure domain helpers into web/src/store/.`);
      violations++;
    }
    if (rel !== "web/src/store/workspace.ts" && /^\s*export\s+\*\s+from\s+/m.test(content)) {
      console.error(`  ✗ [barrel violation] ${rel} must not use secondary 'export * from' (re-export flatly in web/src/store/workspace.ts instead).`);
      violations++;
    }
    if (rel.endsWith("-storage.ts")) {
      console.error(`  ✗ [fragment violation] ${rel} must not split out a separate *-storage.ts scaffold file; keep persistence inside its domain store module.`);
      violations++;
    }
    if (/\bEvents(?:On|Off)\s*\(|\bwindow\b[^\n]*\.runtime\b/.test(content)) {
      console.error(`  ✗ [layering violation] ${rel} must not access Wails window.runtime or EventsOn/EventsOff directly in store/; wrap host runtime bridges in web/src/services/.`);
      violations++;
    }
  } else if (rel.startsWith("web/src/components/")) {
    if (/\blocalStorage\b/.test(content)) {
      console.error(`  ✗ [layering violation] ${rel} must not access localStorage directly in components/; move persistence into web/src/store/.`);
      violations++;
    }
    if (/\bEvents(?:On|Off)\s*\(|\bwindow\b[^\n]*\.runtime\b/.test(content)) {
      console.error(`  ✗ [layering violation] ${rel} must not access Wails window.runtime or EventsOn/EventsOff directly in components/; route through web/src/services/ and web/src/store/.`);
      violations++;
    }
    const { hasRuntimeImportStmt, usedMembers } = extractRuntimeServiceUsage(rel, content);
    const allowEntry = COMPONENT_SERVICE_READONLY_ALLOWLIST[rel];
    if (hasRuntimeImportStmt) {
      if (!allowEntry) {
        console.error(
          `  ✗ [layering violation] ${rel} must only 'import type' from services/ (route state/writes through web/src/store/, or register read-only queries in COMPONENT_SERVICE_READONLY_ALLOWLIST).`
        );
        violations++;
      } else {
        seenAllowlistFiles.add(rel);
        for (const used of usedMembers) {
          if (!allowEntry.allowed.includes(used)) {
            console.error(
              `  ✗ [layering violation] ${rel} uses non-whitelisted services member '${used}' (allowed: ${allowEntry.allowed.join(", ")}). Route writes through web/src/store/.`
            );
            violations++;
          }
        }
        for (const allowedMember of allowEntry.allowed) {
          if (!usedMembers.has(allowedMember)) {
            console.error(
              `  ✗ [stale allowlist] ${rel} no longer uses whitelisted services member '${allowedMember}'; update COMPONENT_SERVICE_READONLY_ALLOWLIST in web/scripts/check-lines.ts.`
            );
            violations++;
          }
        }
      }
    }
  } else if (rel.startsWith("work/web/")) {
    if (/["'`]\/(?:session|event|permission|project|pty|agent|command|lsp)(?:[/"'`?]|$)/.test(content)) {
      console.error(`  ✗ [gateway plane violation] ${rel} must not call raw upstream paths ('/session', '/event', '/permission', '/project', '/pty', '/agent', '/command', '/lsp'); route through '/api/hoxi/*'.`);
      violations++;
    }
    if (rel.startsWith("work/web/components/")) {
      if (/\blocalStorage\b/.test(content)) {
        console.error(`  ✗ [layering violation] ${rel} must not access localStorage directly in components/; move persistence into work/web/store/.`);
        violations++;
      }
      if (/\bEvents(?:On|Off)\s*\(|\bwindow\b[^\n]*\.runtime\b/.test(content)) {
        console.error(`  ✗ [layering violation] ${rel} must not access Wails window.runtime or EventsOn/EventsOff directly in components/; route through services/ and store/.`);
        violations++;
      }
    }
    if (rel.startsWith("work/web/store/")) {
      if (!/^[a-z0-9-]+\.ts$/.test(baseName)) {
        console.error(`  ✗ [naming violation] ${rel} must use lowercase kebab-case.ts filename.`);
        violations++;
      }
      const badImport = content.match(/(?:from\s+|import\s*\(\s*)["'][^"']*\/components(?:\/|["'])/);
      if (badImport) {
        console.error(`  ✗ [layering violation] ${rel} must not import from components/ (${badImport[0]}).`);
        violations++;
      }
      if (rel.endsWith("-storage.ts")) {
        console.error(`  ✗ [fragment violation] ${rel} must not split out a separate *-storage.ts scaffold file.`);
        violations++;
      }
    }
  } else if (rel.startsWith("web/src/i18n/") && /domain-.*-types\.ts$/.test(rel)) {
    console.error(`  ✗ [i18n violation] ${rel} must not define manual i18n interface files; types are automatically inferred from en-US in web/src/i18n/types.ts.`);
    violations++;
  } else if (rel.startsWith("work/go/") && rel.endsWith(".go")) {
    if (!/^[a-z0-9_]+\.go$/.test(baseName)) {
      console.error(`  ✗ [naming violation] ${rel} must use lowercase snake_case.go filename.`);
      violations++;
    }
    if (
      (!optionalWorkHostPrefix || !rel.startsWith(optionalWorkHostPrefix)) &&
      !rel.endsWith("_test.go") &&
      optionalWorkForbiddenRe.test(content)
    ) {
      console.error(`  ✗ [layering violation] ${rel} must not reverse-import host top-level packages (${optionalWorkForbiddenPkgs.join(", ")}).`);
      violations++;
    }
  } else if (rel.startsWith("internal/") && rel.endsWith(".go")) {
    if (!/^[a-z0-9_]+\.go$/.test(baseName)) {
      console.error(`  ✗ [naming violation] ${rel} must use lowercase snake_case.go filename.`);
      violations++;
    }
    if (/type\s+desktopGateway\s*=/.test(content)) {
      console.error(`  ✗ [boundary violation] ${rel} must not define legacy 'type desktopGateway =' alias; use explicit package receiver (*Service / *Gateway).`);
      violations++;
    }
    if (
      !rel.startsWith("internal/app/") &&
      !rel.startsWith("internal/cli/") &&
      !rel.startsWith("internal/gateway/") &&
      !rel.endsWith("_test.go") &&
      /"github\.com\/hoxiai\/hoxi\/internal\/(?:gateway|app|cli)"/.test(content)
    ) {
      console.error(`  ✗ [layering violation] ${rel} must not reverse-import internal/gateway, internal/app, or internal/cli.`);
      violations++;
    }
    if (
      !rel.startsWith("internal/app/") &&
      !rel.startsWith("internal/cli/") &&
      !rel.startsWith("internal/gateway/") &&
      !rel.startsWith("internal/provider/") &&
      !rel.endsWith("_test.go") &&
      /"github\.com\/hoxiai\/hoxi\/internal\/provider"/.test(content)
    ) {
      console.error(`  ✗ [layering violation] ${rel} must not import internal/provider directly; inject llm.Client from internal/gateway.`);
      violations++;
    }
    if (
      rel === "internal/gateway/tunnel.go" &&
      /\btunnelRoutePrefixes\b/.test(content)
    ) {
      console.error(`  ✗ [tunnel guard violation] ${rel} must use explicit (method, pattern) tunnelRoutes, never prefix-based tunnelRoutePrefixes.`);
      violations++;
    }
    if (!rel.endsWith("_test.go")) {
      const pkgDir = path.posix.dirname(rel).replace(/^internal\//, "");
      const internalImports = [
        ...content.matchAll(/"github\.com\/hoxiai\/hoxi\/internal\/([^"]+)"/g),
      ].map((m) => m[1]);
      if (GO_BASE_PACKAGES.has(pkgDir)) {
        for (const imp of internalImports) {
          if (!GO_BASE_PACKAGES.has(imp)) {
            console.error(
              `  ✗ [layering violation] base package ${rel} (${pkgDir}) must not import non-base package internal/${imp}.`
            );
            violations++;
          }
        }
      } else if (pkgDir !== "app" && pkgDir !== "cli" && pkgDir !== "gateway") {
        const allowedDomains = new Set(GO_ALLOWED_DOMAIN_IMPORTS[pkgDir] || []);
        for (const imp of internalImports) {
          if (imp !== pkgDir && !GO_BASE_PACKAGES.has(imp) && !allowedDomains.has(imp)) {
            console.error(
              `  ✗ [layering violation] domain package ${rel} (${pkgDir}) must not cross-import domain package internal/${imp}; wire cross-domain coordination in internal/gateway.`
            );
            violations++;
          }
        }
      }
    }
    if (
      !rel.startsWith("internal/provider/") &&
      !rel.endsWith("_test.go") &&
      rel !== "internal/handoff/grok_bridge.go" &&
      /["']\/(?:v1\/messages|chat\/completions)["']/.test(content)
    ) {
      console.error(`  ✗ [boundary violation] ${rel} must not hand-roll '/v1/messages' or '/chat/completions' requests; reuse callSimpleLLM in internal/provider/http.go.`);
      violations++;
    }
  }
}

for (const [allowFile, allowEntry] of Object.entries(COMPONENT_SERVICE_READONLY_ALLOWLIST)) {
  if (!allowEntry.reason.trim()) {
    console.error(`  ✗ [allowlist violation] ${allowFile} is missing a reason in COMPONENT_SERVICE_READONLY_ALLOWLIST.`);
    violations++;
  }
  if (!seenAllowlistFiles.has(allowFile)) {
    console.error(
      `  ✗ [stale allowlist] ${allowFile} no longer has runtime imports from services/; remove it from COMPONENT_SERVICE_READONLY_ALLOWLIST in web/scripts/check-lines.ts.`
    );
    violations++;
  }
}

if (violations > 0) {
  console.error(`\n[lint:lines] ✗ ${violations} architectural or line-limit violation(s) found.`);
  process.exit(1);
} else {
  console.log(`[lint:lines] ✓ All ${files.length} source files comply with the ${MAX_LINES}-line limit and layering boundaries.`);
}
