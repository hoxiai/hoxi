// web/scripts/check-cycles.ts
// Fails when web/src or work/web has a circular runtime import or a synchronous
// Solid reactive hook (e.g. createMemo) referencing a later const/let binding
// (Temporal Dead Zone). Type-only imports and lazy `import()` calls are ignored.
import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import type tsType from "typescript";

const ts = createRequire(path.resolve(process.cwd(), "package.json"))("typescript") as typeof tsType;

const WEB_ROOT = path.resolve(process.cwd());
const REPO_ROOT = path.resolve(WEB_ROOT, "..");
const SRC = path.resolve(WEB_ROOT, "src");
const EXTENSIONS = [".ts", ".tsx"];

function resolveWorktreeMainRoot(dir: string): string | null {
  try {
    const dotGit = path.join(dir, ".git");
    if (!fs.statSync(dotGit).isFile()) return null;
    const match = fs.readFileSync(dotGit, "utf8").match(/^gitdir:\s*(.+)$/m);
    if (!match) return null;
    const commonGitDir = path.resolve(path.resolve(dir, match[1].trim()), "../..");
    return path.basename(commonGitDir) === ".git" ? path.dirname(commonGitDir) : null;
  } catch {
    return null;
  }
}

function resolveWorkWebDir(): string | null {
  if (process.env.HOXI_DISABLE_WORK_EXT === "1") return null;
  const mainRoot = resolveWorktreeMainRoot(REPO_ROOT);
  const candidates = process.env.HOXI_WORK_DIR
    ? [path.resolve(WEB_ROOT, process.env.HOXI_WORK_DIR)]
    : [
        path.resolve(REPO_ROOT, "work"),
        ...(mainRoot ? [path.resolve(mainRoot, "work")] : []),
        path.resolve(WEB_ROOT, "../../hoxi-ext"),
        path.resolve(WEB_ROOT, "../../../../../hoxi-ext"),
      ];
  for (const candidate of candidates) {
    const entry = path.join(candidate, "web/index.tsx");
    if (fs.existsSync(entry) && fs.statSync(entry).isFile()) {
      return path.join(candidate, "web");
    }
  }
  return null;
}

const WORK_WEB = resolveWorkWebDir();
const WORK_EXT_ENTRY = WORK_WEB ? path.join(WORK_WEB, "index.tsx") : null;

function listSources(dir: string): string[] {
  const out: string[] = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      if (entry.name !== "__tests__" && entry.name !== "tests" && entry.name !== "node_modules") {
        out.push(...listSources(full));
      }
    } else if (EXTENSIONS.some((ext) => entry.name.endsWith(ext)) && !entry.name.endsWith(".d.ts")) {
      out.push(full);
    }
  }
  return out;
}

function resolveCandidates(base: string): string | undefined {
  const candidates = [
    base,
    ...EXTENSIONS.map((ext) => base + ext),
    ...EXTENSIONS.map((ext) => path.join(base, "index" + ext)),
  ];
  return candidates.find((p) => fs.existsSync(p) && fs.statSync(p).isFile());
}

// Vite's `surface-extension` alias redirects only specifiers that resolve to the
// core stub. Imports inside the work repo itself (for example `./surface-extension`
// or a path that lands back on the work entry) resolve literally, so mirroring
// that here keeps the cycle graph identical to the bundle.
function isCoreSurfaceExtensionImport(from: string, spec: string): boolean {
  if (!WORK_EXT_ENTRY || !/(?:^|[\/\\])surface-extension(?:\.ts)?$/.test(spec)) return false;
  if (!spec.startsWith("./") && !spec.startsWith("../")) return true;
  const literal = resolveCandidates(path.resolve(path.dirname(from), spec));
  return Boolean(literal && path.resolve(literal) !== path.resolve(WORK_EXT_ENTRY));
}

function resolveImport(from: string, spec: string): string | undefined {
  if (isCoreSurfaceExtensionImport(from, spec)) {
    return WORK_EXT_ENTRY ?? undefined;
  }
  if (spec.startsWith("@hoxi-core/")) {
    return resolveCandidates(path.join(SRC, spec.slice("@hoxi-core/".length)));
  }
  if (spec.startsWith("./") || spec.startsWith("../")) {
    return resolveCandidates(path.resolve(path.dirname(from), spec));
  }
  return undefined;
}

function isTrackedSpecifier(spec: string): boolean {
  return (
    spec.startsWith("./") ||
    spec.startsWith("../") ||
    spec.startsWith("@hoxi-core/") ||
    /(?:^|[\/\\])surface-extension(?:\.ts)?$/.test(spec)
  );
}

function hasRuntimeImportClause(clause: ts.ImportClause | undefined): boolean {
  if (!clause) return true; // Side-effect `import "./x"` executes at module init.
  if (clause.isTypeOnly) return false;
  if (clause.name) return true;
  const bindings = clause.namedBindings;
  if (!bindings) return false;
  if (ts.isNamespaceImport(bindings)) return true;
  return bindings.elements.some((el) => !el.isTypeOnly);
}

function hasRuntimeExportClause(decl: ts.ExportDeclaration): boolean {
  if (decl.isTypeOnly) return false;
  if (!decl.exportClause || ts.isNamespaceExport(decl.exportClause)) return true;
  return decl.exportClause.elements.some((el) => !el.isTypeOnly);
}

const SYNC_SOLID_HOOKS = new Set([
  "createMemo",
  "createComputed",
  "createRenderEffect",
  "createSelector",
  "untrack",
  "batch",
  "createRoot",
]);

function collectBindingNames(nameNode: ts.BindingName, out: (name: string) => void): void {
  if (ts.isIdentifier(nameNode)) {
    out(nameNode.text);
  } else if (ts.isArrayBindingPattern(nameNode) || ts.isObjectBindingPattern(nameNode)) {
    for (const el of nameNode.elements) {
      if (ts.isBindingElement(el)) collectBindingNames(el.name, out);
    }
  }
}

function getParamNames(fn: ts.FunctionLikeDeclarationBase): string[] {
  const names: string[] = [];
  for (const p of fn.parameters) collectBindingNames(p.name, (n) => names.push(n));
  return names;
}

function isNonValueIdentifier(node: ts.Identifier): boolean {
  const parent = node.parent;
  if (!parent) return false;
  if (ts.isPropertyAccessExpression(parent) && parent.name === node) return true;
  if (ts.isPropertyAssignment(parent) && parent.name === node) return true;
  if (ts.isPropertySignature(parent) && parent.name === node) return true;
  if (ts.isJsxAttribute(parent) && parent.name === node) return true;
  if (ts.isVariableDeclaration(parent) && parent.name === node) return true;
  if (ts.isBindingElement(parent) && (parent.name === node || parent.propertyName === node)) return true;
  if (ts.isParameter(parent) && parent.name === node) return true;
  if (ts.isFunctionDeclaration(parent) && parent.name === node) return true;
  if (ts.isClassDeclaration(parent) && parent.name === node) return true;
  if (ts.isMethodDeclaration(parent) && parent.name === node) return true;
  if (ts.isPropertyDeclaration(parent) && parent.name === node) return true;
  if (ts.isGetAccessorDeclaration(parent) && parent.name === node) return true;
  if (ts.isSetAccessorDeclaration(parent) && parent.name === node) return true;
  if (ts.isEnumMember(parent) && parent.name === node) return true;
  if (ts.isLabeledStatement(parent) && parent.label === node) return true;
  if (ts.isImportSpecifier(parent) || ts.isImportClause(parent) || ts.isNamespaceImport(parent)) return true;
  if (ts.isExportSpecifier(parent) || ts.isTypeParameterDeclaration(parent)) return true;
  return false;
}

function findSyncReactiveTDZ(sf: ts.SourceFile, file: string): string[] {
  const issues: string[] = [];
  const rel = path.relative(REPO_ROOT, file);

  function checkBlock(stmts: ts.NodeArray<ts.Statement>): void {
    // Map lexical (const/let) variable name -> [stmtIdx, declSubIdx]
    const declOrder = new Map<string, [number, number]>();
    const fnBodies = new Map<string, ts.FunctionLikeDeclarationBase>();

    stmts.forEach((st, stmtIdx) => {
      if (ts.isVariableStatement(st)) {
        const flags = st.declarationList.flags;
        const isLexical = Boolean((flags & ts.NodeFlags.Const) || (flags & ts.NodeFlags.Let));
        st.declarationList.declarations.forEach((d, subIdx) => {
          if (isLexical) {
            collectBindingNames(d.name, (name) => {
              if (!declOrder.has(name)) declOrder.set(name, [stmtIdx, subIdx]);
            });
          }
          if (
            ts.isIdentifier(d.name) &&
            d.initializer &&
            (ts.isArrowFunction(d.initializer) || ts.isFunctionExpression(d.initializer))
          ) {
            fnBodies.set(d.name.text, d.initializer);
          }
        });
      } else if (ts.isFunctionDeclaration(st) && st.name) {
        fnBodies.set(st.name.text, st);
      }
    });

    if (declOrder.size === 0) return;

    function isBeforeInit(
      name: string,
      stmtIdx: number,
      subIdx: number,
    ): boolean {
      const target = declOrder.get(name);
      if (!target) return false;
      const [declStmtIdx, declSubIdx] = target;
      return declStmtIdx > stmtIdx || (declStmtIdx === stmtIdx && declSubIdx >= subIdx);
    }

    function checkNode(
      node: ts.Node | undefined,
      stmtIdx: number,
      subIdx: number,
      shadowed: ReadonlySet<string>,
      visitedFns: ReadonlySet<string>,
      inSyncHook: boolean,
    ): void {
      if (!node) return;
      if (
        ts.isTypeNode(node) ||
        ts.isInterfaceDeclaration(node) ||
        ts.isTypeAliasDeclaration(node) ||
        ts.isImportDeclaration(node)
      ) {
        return;
      }

      if (ts.isCallExpression(node) && ts.isIdentifier(node.expression)) {
        const callee = node.expression.text;
        if (SYNC_SOLID_HOOKS.has(callee)) {
          const arg0 = node.arguments[0];
          if (arg0 && (ts.isArrowFunction(arg0) || ts.isFunctionExpression(arg0))) {
            const nextShadow = new Set([...shadowed, ...getParamNames(arg0)]);
            checkNode(arg0.body, stmtIdx, subIdx, nextShadow, visitedFns, true);
          } else if (
            arg0 &&
            ts.isCallExpression(arg0) &&
            ts.isIdentifier(arg0.expression) &&
            arg0.expression.text === "on"
          ) {
            // createMemo(on(deps, fn, opts?)) runs deps synchronously, and fn synchronously unless defer: true
            const depsArg = arg0.arguments[0];
            const fnArg = arg0.arguments[1];
            const optsArg = arg0.arguments[2];
            const inspectDeps = (d: ts.Expression | undefined) => {
              if (!d) return;
              if (ts.isArrowFunction(d) || ts.isFunctionExpression(d)) {
                checkNode(d.body, stmtIdx, subIdx, new Set([...shadowed, ...getParamNames(d)]), visitedFns, true);
              } else if (ts.isArrayLiteralExpression(d)) {
                for (const el of d.elements) inspectDeps(el);
              } else {
                checkNode(d, stmtIdx, subIdx, shadowed, visitedFns, true);
              }
            };
            inspectDeps(depsArg);
            const hasDeferTrue =
              optsArg &&
              ts.isObjectLiteralExpression(optsArg) &&
              optsArg.properties.some(
                (p) =>
                  ts.isPropertyAssignment(p) &&
                  ts.isIdentifier(p.name) &&
                  p.name.text === "defer" &&
                  p.initializer.kind === ts.SyntaxKind.TrueKeyword,
              );
            if (!hasDeferTrue && fnArg && (ts.isArrowFunction(fnArg) || ts.isFunctionExpression(fnArg))) {
              checkNode(fnArg.body, stmtIdx, subIdx, new Set([...shadowed, ...getParamNames(fnArg)]), visitedFns, true);
            }
          }
          for (let i = 1; i < node.arguments.length; i++) {
            checkNode(node.arguments[i], stmtIdx, subIdx, shadowed, visitedFns, inSyncHook);
          }
          return;
        }
        if (inSyncHook && !shadowed.has(callee) && fnBodies.has(callee) && !visitedFns.has(callee)) {
          const nextVisited = new Set(visitedFns);
          nextVisited.add(callee);
          const fn = fnBodies.get(callee)!;
          if (fn.body) {
            checkNode(fn.body, stmtIdx, subIdx, new Set([...shadowed, ...getParamNames(fn)]), nextVisited, true);
          }
        }
      }

      if (ts.isFunctionLike(node) || ts.isClassLike(node)) return;

      if (inSyncHook && ts.isIdentifier(node)) {
        if (!isNonValueIdentifier(node) && !shadowed.has(node.text) && isBeforeInit(node.text, stmtIdx, subIdx)) {
          const pos = sf.getLineAndCharacterOfPosition(node.getStart(sf));
          issues.push(`${rel}:${pos.line + 1}:${pos.character + 1} reads "${node.text}" synchronously before initialization`);
        }
        return;
      }

      if (ts.isBlock(node)) {
        const localShadow = new Set(shadowed);
        for (const s of node.statements) {
          if (ts.isVariableStatement(s)) {
            for (const d of s.declarationList.declarations) {
              collectBindingNames(d.name, (n) => localShadow.add(n));
            }
          } else if (ts.isFunctionDeclaration(s) && s.name) {
            localShadow.add(s.name.text);
          }
          checkNode(s, stmtIdx, subIdx, localShadow, visitedFns, inSyncHook);
        }
        return;
      }

      if (ts.isCatchClause(node)) {
        const localShadow = new Set(shadowed);
        if (node.variableDeclaration) collectBindingNames(node.variableDeclaration.name, (n) => localShadow.add(n));
        checkNode(node.block, stmtIdx, subIdx, localShadow, visitedFns, inSyncHook);
        return;
      }

      if (ts.isForStatement(node) || ts.isForInStatement(node) || ts.isForOfStatement(node)) {
        const localShadow = new Set(shadowed);
        const init = node.initializer;
        if (init && ts.isVariableDeclarationList(init)) {
          for (const d of init.declarations) collectBindingNames(d.name, (n) => localShadow.add(n));
        }
        ts.forEachChild(node, (child) => checkNode(child, stmtIdx, subIdx, localShadow, visitedFns, inSyncHook));
        return;
      }

      ts.forEachChild(node, (child) => checkNode(child, stmtIdx, subIdx, shadowed, visitedFns, inSyncHook));
    }

    stmts.forEach((st, stmtIdx) => {
      if (ts.isVariableStatement(st)) {
        st.declarationList.declarations.forEach((d, subIdx) => {
          checkNode(d.initializer, stmtIdx, subIdx, new Set(), new Set(), false);
        });
      } else {
        checkNode(st, stmtIdx, 0, new Set(), new Set(), false);
      }
    });
  }

  function walkAST(node: ts.Node): void {
    if (ts.isBlock(node) || ts.isSourceFile(node)) checkBlock(node.statements);
    ts.forEachChild(node, walkAST);
  }
  walkAST(sf);
  return issues;
}

function analyzeSource(file: string): { imports: string[]; tdzIssues: string[] } {
  const text = fs.readFileSync(file, "utf8");
  const kind = file.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS;
  const sf = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true, kind);
  const specs: string[] = [];
  for (const stmt of sf.statements) {
    if (ts.isImportDeclaration(stmt) && ts.isStringLiteral(stmt.moduleSpecifier)) {
      const spec = stmt.moduleSpecifier.text;
      if (isTrackedSpecifier(spec) && hasRuntimeImportClause(stmt.importClause)) {
        specs.push(spec);
      }
    } else if (ts.isExportDeclaration(stmt) && stmt.moduleSpecifier && ts.isStringLiteral(stmt.moduleSpecifier)) {
      const spec = stmt.moduleSpecifier.text;
      if (isTrackedSpecifier(spec) && hasRuntimeExportClause(stmt)) {
        specs.push(spec);
      }
    }
  }
  return {
    imports: specs.map((spec) => resolveImport(file, spec)).filter((p): p is string => Boolean(p)),
    tdzIssues: findSyncReactiveTDZ(sf, file),
  };
}

const roots = [SRC, ...(WORK_WEB ? [WORK_WEB] : [])];
const graph = new Map<string, string[]>();
const tdzIssues: string[] = [];
for (const root of roots) {
  for (const file of listSources(root)) {
    const analyzed = analyzeSource(file);
    graph.set(file, analyzed.imports);
    tdzIssues.push(...analyzed.tdzIssues);
  }
}

const state = new Map<string, "visiting" | "done">();
const stack: string[] = [];
const cycles = new Set<string>();

function visit(node: string): void {
  state.set(node, "visiting");
  stack.push(node);
  for (const next of graph.get(node) ?? []) {
    if (state.get(next) === "visiting") {
      const cycle = stack.slice(stack.indexOf(next)).map((p) => path.relative(REPO_ROOT, p));
      cycles.add(cycle.join(" > "));
    } else if (!state.has(next) && graph.has(next)) {
      visit(next);
    }
  }
  stack.pop();
  state.set(node, "done");
}

for (const node of graph.keys()) if (!state.has(node)) visit(node);

if (cycles.size > 0) {
  console.error(`[lint:cycles] ✗ Found ${cycles.size} circular runtime import(s):`);
  for (const cycle of cycles) console.error(`  ✗ ${cycle}`);
  console.error("  Move the shared piece into its own module instead of importing a parent back.");
  process.exit(1);
}
if (tdzIssues.length > 0) {
  console.error(`[lint:cycles] ✗ Found ${tdzIssues.length} synchronous SolidJS TDZ reference(s):`);
  for (const issue of tdzIssues) console.error(`  ✗ ${issue}`);
  console.error("  Declare const/let signals and memos before reading them synchronously in createMemo/createComputed/etc.");
  process.exit(1);
}
console.log(`[lint:cycles] ✓ No circular runtime imports or synchronous reactive TDZ across ${graph.size} source files.`);

if (WORK_WEB) {
  const workTsconfig = path.resolve(WORK_WEB, "../tsconfig.json");
  if (fs.existsSync(workTsconfig)) {
    const cfgFile = ts.readConfigFile(workTsconfig, ts.sys.readFile);
    if (cfgFile.error) {
      console.error(ts.flattenDiagnosticMessageText(cfgFile.error.messageText, "\n"));
      process.exit(1);
    }
    const parsed = ts.parseJsonConfigFileContent(
      cfgFile.config,
      ts.sys,
      path.dirname(workTsconfig),
    );
    const program = ts.createProgram(parsed.fileNames, parsed.options);
    const diagnostics = [
      ...parsed.errors,
      ...ts.getPreEmitDiagnostics(program),
    ];
    if (diagnostics.length > 0) {
      const host: tsType.FormatDiagnosticsHost = {
        getCanonicalFileName: (p) => p,
        getCurrentDirectory: () => REPO_ROOT,
        getNewLine: () => "\n",
      };
      console.error(`[lint:work-tsc] ✗ TypeScript errors in ${path.relative(REPO_ROOT, workTsconfig)}:`);
      console.error(ts.formatDiagnosticsWithColorAndContext(diagnostics, host));
      process.exit(1);
    }
    console.log(`[lint:work-tsc] ✓ Work surface TypeScript check passed (${parsed.fileNames.length} files).`);
  }
}
