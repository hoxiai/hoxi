// Subcommand judges and argv classifiers for unattended-policy.js.
// Mirrors internal/runner/shellpolicy/unattended_tools.go and
// unattendedArgvCategory in internal/runner/shellpolicy/unattended.go.

const set = (...items) => new Set(items);
const baseName = (p) => p.slice(p.lastIndexOf("/") + 1).toLowerCase();

const GIT_EXEC_CONFIG_RE = /^(?:alias\.|core\.(?:pager|editor|sshcommand|fsmonitor|hookspath|askpass)|sequence\.editor|diff\.external|credential\.|gpg\.|uploadpack\.|receivepack\.|[^=]*\.(?:command|cmd|textconv|process|program|helper|clean|smudge)=)/i;
const EGRESS_ARG_RE = /(?:(?:authorization|x-api-key)\s*:|\bbearer\s+\S|--oauth2-bearer\b|\$\{?[A-Za-z_][A-Za-z0-9_]*(?:_KEY|_TOKEN|_SECRET)\b)/i;
const EGRESS_HEADER_KEY_RE = /\b(?:authorization|bearer|x-api-key)\b/i;

const GIT_GLOBAL_VALUE_FLAGS = set("-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path");
const KNOWN_GIT_SUBCOMMANDS = set("add", "am", "annotate", "apply", "archive", "bisect", "blame", "branch", "bundle",
  "cat-file", "check-attr", "check-ignore", "check-mailmap", "check-ref-format", "checkout", "checkout-index",
  "cherry", "cherry-pick", "clean", "clone", "column", "commit", "commit-graph", "commit-tree", "config",
  "count-objects", "describe", "diff", "diff-files", "diff-index", "diff-tree", "difftool", "fetch",
  "fetch-pack", "for-each-ref", "format-patch", "fsck", "gc", "grep", "hash-object", "help", "init",
  "interpret-trailers", "lfs", "log", "ls-files", "ls-remote", "ls-tree", "maintenance", "merge", "merge-base",
  "merge-file", "merge-tree", "mergetool", "mktree", "mv", "name-rev", "notes", "pack-refs", "patch-id",
  "prune", "pull", "push", "range-diff", "read-tree", "rebase", "reflog", "remote", "repack", "replace",
  "request-pull", "rerere", "reset", "restore", "rev-list", "rev-parse", "revert", "rm", "send-email",
  "send-pack", "http-push", "shortlog", "show", "show-branch", "show-ref", "sparse-checkout", "stash", "status",
  "stripspace", "submodule", "subtree", "switch", "symbolic-ref", "tag", "update-index", "update-ref", "var",
  "verify-commit", "verify-tag", "version", "whatchanged", "worktree", "write-tree", "credential",
  "credential-osxkeychain", "credential-store", "credential-cache", "fast-export", "fast-import",
  "filter-branch", "gui", "citool", "hook", "index-pack", "pack-objects", "unpack-objects", "verify-pack",
  "mktag", "multi-pack-index", "prune-packed", "update-server-info", "fmt-merge-msg", "bugreport",
  "show-index", "get-tar-commit-id", "mailinfo", "mailsplit", "merge-index", "replay", "unpack-file");

const TOOL_GLOBAL_VALUE_FLAGS = {
  npm: set("--prefix", "-C", "--userconfig", "--globalconfig", "--cache", "--registry", "--workspace", "-w", "--loglevel"),
  pnpm: set("--dir", "-C", "--filter", "-F", "--filter-prod", "--config", "--store-dir", "--loglevel", "--reporter"),
  yarn: set("--cwd", "--registry", "--cache-folder", "--modules-folder"),
  bun: set("--cwd", "-c", "--config", "--env-file"),
  cargo: set("--manifest-path", "--target-dir", "--color", "--config", "-Z", "-C"),
  gh: set("-R", "--repo", "--hostname"),
  docker: set("-H", "--host", "--context", "-c", "--config", "-l", "--log-level", "--tlscacert", "--tlscert", "--tlskey"),
  terraform: set("-chdir"),
  kubectl: set("-n", "--namespace", "--context", "--kubeconfig", "--cluster", "--user", "-s", "--server", "--token", "--as", "--as-group", "--as-uid", "--cache-dir", "--certificate-authority", "--client-certificate", "--client-key", "--request-timeout", "-v", "--v"),
  helm: set("-n", "--namespace", "--kube-context", "--kubeconfig", "--kube-apiserver", "--kube-as-user", "--kube-as-group", "--kube-ca-file", "--kube-token", "--registry-config", "--repository-cache", "--repository-config"),
  security: set("-p"),
  aws: set("--profile", "--region", "--output", "--endpoint-url", "--ca-bundle", "--cli-connect-timeout", "--cli-read-timeout"),
  gcloud: set("--project", "--account", "--configuration", "--impersonate-service-account", "--format", "--verbosity"),
  az: set("--subscription", "-o", "--output", "--query"),
};

function firstNonFlagString(args) {
  for (let i = 0; i < args.length; i++) {
    if (args[i] === "--") return null;
    if (args[i].startsWith("-")) continue;
    return { sub: args[i], rest: args.slice(i + 1) };
  }
  return null;
}

function toolSubcommandStrings(base, args) {
  const valFlags = TOOL_GLOBAL_VALUE_FLAGS[base];
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a === "--") return null;
    if (base === "cargo" && a.startsWith("+")) continue;
    if (a.startsWith("-")) {
      if (valFlags?.has(a)) i++;
      continue;
    }
    return { sub: a, rest: args.slice(i + 1) };
  }
  return null;
}

function hasHTTPEgressArgs(args) {
  if (EGRESS_ARG_RE.test(args.join(" "))) return true;
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a === "-H" || a === "--header" || a === "--proxy-header") {
      if (i + 1 < args.length && EGRESS_HEADER_KEY_RE.test(args[i + 1])) return true;
      i++;
      continue;
    }
    if (a.startsWith("--header=") || a.startsWith("--proxy-header=") || (a.startsWith("-H") && a.length > 2)) {
      if (EGRESS_HEADER_KEY_RE.test(a)) return true;
    }
  }
  return false;
}

function gitHasSubcommand(args, name) {
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a === "--") return false;
    if (["-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path"].includes(a)) i++;
    else if (!a.startsWith("-")) return a === name;
  }
  return false;
}

export function argvHas(args, name) {
  for (const a of args) {
    if (a === "--") return false;
    if (!a.startsWith("-") && a === name) return true;
  }
  return false;
}

export function argvCategory(words) {
  const base = baseName(words[0]);
  const rest = words.slice(1);
  switch (base) {
    case "sudo": case "su": case "doas": return "privilege";
    case "git": if (gitHasSubcommand(rest, "push")) return "publish"; break;
    case "gh": {
      const parsed = toolSubcommandStrings("gh", rest);
      const next = parsed ? firstNonFlagString(parsed.rest)?.sub : "";
      if (parsed && ((parsed.sub === "release" && next === "create") || (parsed.sub === "pr" && next === "merge"))) return "publish";
      break;
    }
    case "npm": case "pnpm": case "yarn": case "bun": {
      const parsed = toolSubcommandStrings(base, rest);
      if (parsed?.sub === "publish") return "publish";
      if (base === "yarn" && parsed?.sub === "npm" && firstNonFlagString(parsed.rest)?.sub === "publish") return "publish";
      break;
    }
    case "cargo": if (toolSubcommandStrings("cargo", rest)?.sub === "publish") return "publish"; break;
    case "twine": if (toolSubcommandStrings("twine", rest)?.sub === "upload") return "publish"; break;
    case "gem": if (toolSubcommandStrings("gem", rest)?.sub === "push") return "publish"; break;
    case "docker": {
      const parsed = toolSubcommandStrings("docker", rest);
      if (parsed?.sub === "push") return "publish";
      if ((parsed?.sub === "image" || parsed?.sub === "manifest") && firstNonFlagString(parsed.rest)?.sub === "push") return "publish";
      break;
    }
    case "terraform": {
      const sub = toolSubcommandStrings("terraform", rest)?.sub;
      if (sub === "apply" || sub === "destroy") return "publish";
      break;
    }
    case "kubectl": {
      const sub = toolSubcommandStrings("kubectl", rest)?.sub;
      if (sub === "apply" || sub === "delete") return "publish";
      break;
    }
    case "helm": {
      const sub = toolSubcommandStrings("helm", rest)?.sub;
      if (sub === "install" || sub === "upgrade") return "publish";
      break;
    }
    case "curl": case "wget": case "http": if (hasHTTPEgressArgs(rest)) return "egress"; break;
    case "hoxi": case "hoxi.exe":
      if (rest.length >= 1 && rest[0].toLowerCase() === "schedule") {
        const sub = (rest[1] || "").toLowerCase();
        if (!["list", "ls", "history", "runs", "help", "-h", "--help"].includes(sub)) return "tool";
      }
      break;
  }
  if (base === "ai-release.sh" || words[0].toLowerCase().endsWith("scripts/ai-release.sh")) return "publish";
  return "";
}

function ghApiWrites(args) {
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a === "-X" || a === "--method") {
      if (i + 1 < args.length && args[i + 1].toUpperCase() !== "GET") return true;
    } else if ((a.startsWith("--method=") && a.slice(9).toUpperCase() !== "GET") ||
      (a.startsWith("-X") && a.length > 2 && a.slice(2).toUpperCase() !== "GET")) return true;
    else if (["-f", "-F", "--field", "--raw-field", "--input"].includes(a) ||
      a.startsWith("--field=") || a.startsWith("--raw-field=") || a.startsWith("--input=")) return true;
  }
  return false;
}

function joinedCategory(words, depth, ctx, skipOptions, scriptCategory) {
  const parts = [];
  for (const w of words) {
    if (skipOptions && parts.length === 0 && w.text.startsWith("--")) continue;
    if (w.dynamic || w.procSub) return "dynamic";
    parts.push(w.text);
  }
  return parts.length === 0 ? "" : scriptCategory(parts.join(" "), depth + 1, ctx);
}

function gitCategory(args, depth, ctx, deps) {
  let i = 0;
  while (i < args.length && args[i].text.startsWith("-")) {
    const t = args[i].text;
    if (args[i].dynamic) return "dynamic";
    if (t === "-c" || t === "--config-env") {
      const v = args[i + 1];
      if (v && (v.dynamic || GIT_EXEC_CONFIG_RE.test(v.text))) return "dynamic";
      i += 2;
      continue;
    }
    if (GIT_GLOBAL_VALUE_FLAGS.has(t)) i++;
    i++;
  }
  if (i >= args.length) return "";
  const sub = args[i];
  if (sub.dynamic) return "dynamic";
  const rest = args.slice(i + 1);
  const restText = rest.map((a) => a.text);
  if (sub.text === "send-email") return "publish";
  if (sub.text === "credential" || sub.text.startsWith("credential-")) return "secret";
  if (sub.text === "lfs" || sub.text === "subtree") return argvHas(restText, "push") ? "publish" : "";
  if (sub.text === "submodule") {
    const j = restText.indexOf("foreach");
    return j >= 0 ? joinedCategory(rest.slice(j + 1), depth, ctx, true, deps.scriptCategory) : "";
  }
  if (sub.text === "rebase") {
    for (let j = 0; j < rest.length; j++) {
      const a = rest[j];
      if ((a.text === "-x" || a.text === "--exec") && j + 1 < rest.length) {
        const cat = joinedCategory(rest.slice(j + 1, j + 2), depth, ctx, false, deps.scriptCategory);
        if (cat) return cat;
      } else if (a.text.startsWith("--exec=")) {
        if (a.dynamic) return "dynamic";
        const cat = deps.scriptCategory(a.text.slice("--exec=".length), depth + 1, ctx);
        if (cat) return cat;
      }
    }
    return "";
  }
  if (sub.text === "bisect") {
    return restText[0] === "run" && rest.length > 1 ? deps.runnerCategory(rest.slice(1), "", false, depth, ctx) : "";
  }
  return KNOWN_GIT_SUBCOMMANDS.has(sub.text) ? "" : "dynamic";
}

export function toolCategory(base, args, depth, ctx, deps) {
  if (base === "git") return gitCategory(args, depth, ctx, deps);
  const valFlags = TOOL_GLOBAL_VALUE_FLAGS[base];
  let idx = -1;
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a.text === "--" && !a.dynamic) break;
    if (base === "cargo" && !a.dynamic && a.text.startsWith("+")) continue;
    if (a.text.startsWith("-")) {
      if (!a.dynamic && valFlags?.has(a.text)) i++;
      continue;
    }
    if (a.dynamic) return "dynamic";
    idx = i;
    break;
  }
  if (idx < 0) return "";
  const sub = args[idx].text;
  const rest = args.slice(idx + 1);
  const restText = rest.map((a) => a.text);
  const next = restText[0] ?? "";
  switch (base) {
    case "npm": case "pnpm": case "yarn": case "bun":
      if (sub.length >= 3 && "publish".startsWith(sub)) return "publish";
      if (base === "yarn" && sub === "npm") {
        for (const w of rest) {
          if (w.text.startsWith("-")) continue;
          if (w.dynamic) return "dynamic";
          if (w.text.length >= 3 && "publish".startsWith(w.text)) return "publish";
          break;
        }
      }
      break;
    case "gh":
      if (rest.length > 0 && rest[0].dynamic) return "dynamic";
      if (sub === "auth" && (next === "token" || (next === "status" && (restText.includes("-t") || restText.includes("--show-token"))))) return "secret";
      if (sub === "api" && ghApiWrites(restText)) return "publish";
      if ((sub === "release" && ["upload", "edit", "delete"].includes(next)) || (sub === "gist" && next === "create") ||
        (sub === "repo" && ["create", "delete", "edit"].includes(next))) return "publish";
      break;
    case "security":
      if (["find-generic-password", "find-internet-password", "dump-keychain", "export", "find-key", "export-keychain"].includes(sub)) return "secret";
      break;
  }
  return "";
}
