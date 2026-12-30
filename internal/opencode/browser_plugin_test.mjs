import assert from "node:assert/strict";
import fs from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";
import BrowserPlugin from "./browser_plugin.mjs";

test("audio tools are optional, bind session scope, and never accept a forged directory", async (t) => {
  const previous = { ...process.env }, fetch = globalThis.fetch;
  t.after(() => {
    globalThis.fetch = fetch;
    for (const key of ["HOXI_AUDIO_TOOLS", "HOXI_GATEWAY_URL"]) {
      if (previous[key] === undefined) delete process.env[key]; else process.env[key] = previous[key];
    }
  });
  delete process.env.HOXI_AUDIO_TOOLS;
  assert.equal((await BrowserPlugin()).tool.hoxi_music, undefined);
  process.env.HOXI_AUDIO_TOOLS = "true";
  process.env.HOXI_GATEWAY_URL = "http://127.0.0.1:9000";
  const hooks = await BrowserPlugin();
  const ctx = { directory: "/a & b", sessionID: "ses_id", abort: new AbortController().signal };
  for (const kind of ["music", "sound"]) {
    const execute = hooks.tool[`hoxi_${kind}`].execute;
    await assert.rejects(execute({ prompt: "test", directory: "/tmp" }, ctx));
    globalThis.fetch = async (url) => {
      assert.equal(url.pathname, `/api/hoxi/media/${kind}`);
      assert.equal(url.searchParams.get("sessionID"), ctx.sessionID);
      assert.equal(url.searchParams.get("directory"), ctx.directory);
      return Response.json({ ok: true, audios: [{ url: "local", mime: "audio/mpeg" }] });
    };
    assert.equal((await execute({ prompt: "test" }, ctx)).attachments[0].mime, "audio/mpeg");
  }
});

test("standalone browser plugin", async (t) => {
  const previous = { fetch: globalThis.fetch, url: process.env.HOXI_BROWSER_URL, token: process.env.HOXI_BROWSER_TOKEN, tools: process.env.HOXI_CLOUD_TOOLS };
  t.after(() => {
    globalThis.fetch = previous.fetch;
    for (const [key, value] of [["HOXI_BROWSER_URL", previous.url], ["HOXI_BROWSER_TOKEN", previous.token], ["HOXI_CLOUD_TOOLS", previous.tools]]) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
  });
  process.env.HOXI_BROWSER_URL = "http://127.0.0.1:9000/";
  process.env.HOXI_BROWSER_TOKEN = "secret";
  delete process.env.HOXI_CLOUD_TOOLS;
  await t.test("without a cloud extension only local host tools are registered", async () => {
    const local = await BrowserPlugin();
    const cfg = { permission: "allow" };
    await local.config(cfg);
    assert.equal(cfg.permission.hoxi_tools, "deny");
    assert.equal(local.tool.hoxi_tools, undefined);
    for (const name of ["hoxi_browser", "hoxi_computer", "hoxi_image", "hoxi_video", "hoxi_speech"]) {
      assert.equal(typeof local.tool[name].execute, "function");
      assert.doesNotMatch(local.tool[name].description, /hoxi_tools/);
    }
  });
  process.env.HOXI_CLOUD_TOOLS = "1";
  const hooks = await BrowserPlugin({ directory: "/wrong/factory" });
  await t.test("config hook forces browser and tools approval and preserves other permissions", async () => {
    for (const permission of [undefined, "allow", "ask", "deny",
      { hoxi_browser: "allow", hoxi_tools: "allow", "*": "allow", edit: "deny", bash: { "git *": "allow", "*": "ask" } },
      { "*": "allow", hoxi_browser: { "*": "allow" }, hoxi_tools: { "*": "allow" }, read: "allow" }]) {
      const cfg = { model: "test/model", permission };
      const expected = typeof permission === "string" ? { "*": permission } : { ...permission };
      delete expected.hoxi_browser;
      delete expected.hoxi_tools;
      delete expected.hoxi_computer;
      expected.hoxi_browser = "ask";
      expected.hoxi_tools = "ask";
      expected.hoxi_computer = "ask";
      await hooks.config(cfg);
      assert.deepEqual(cfg.permission, expected);
      assert.deepEqual(Object.keys(cfg.permission).slice(-3), ["hoxi_browser", "hoxi_tools", "hoxi_computer"]);
      assert.equal(cfg.model, "test/model");
      await hooks.config(cfg);
      assert.deepEqual(cfg.permission, expected);
    }
  });
  const execute = hooks.tool.hoxi_browser.execute;
  let requests = [], asks = [];
  const controller = new AbortController();
  const context = {
    sessionID: "session&1", directory: "/work tree/\u771f\u5b9e", abort: controller.signal,
    ask: async (request) => { asks.push(request); },
  };
  const state = { title: "Example", url: "https://hoxi.ai", tabs: [], manual: false };
  globalThis.fetch = async (url, options) => {
    requests.push({ url, options });
    return Response.json(state);
  };

  await t.test("all mutations ask before scoped authenticated fetch", async () => {
    for (const action of ["navigate", "back", "forward", "reload", "click", "hover", "drag", "type", "select", "key", "scroll", "dialog", "upload", "batch", "evaluate", "tab_new", "tab_select", "tab_close", "close"]) {
      requests = []; asks = [];
      const result = await execute({ action, text: "document.title", sessionID: "spoof", directory: "/spoof", manual: false }, context);
      assert.equal(asks.length, 1);
      assert.equal(asks[0].permission, "hoxi_browser");
      assert.ok(asks[0].patterns[0].startsWith(action + " "));
      assert.deepEqual(asks[0].always, []);
      assert.equal(asks[0].metadata.sessionID, context.sessionID);
      assert.equal(asks[0].metadata.directory, context.directory);
      assert.equal(requests.length, 1);
      const { url, options } = requests[0];
      assert.equal(url.pathname, "/api/hoxi/browser/action");
      assert.equal(url.searchParams.get("sessionID"), context.sessionID);
      assert.equal(url.searchParams.get("directory"), context.directory);
      assert.equal(options.method, "POST");
      assert.equal(options.headers["X-Hoxi-Agent"], "true");
      assert.equal(options.headers.Authorization, "Bearer secret");
      assert.equal(options.signal, controller.signal);
      assert.equal(options.redirect, "error");
      assert.deepEqual(JSON.parse(options.body), { action, text: "document.title" });
      assert.deepEqual(JSON.parse(result.output), state);
    }
  });

  await t.test("workflow script fields are declared but never authorize standalone evaluate", async () => {
    requests = []; asks = [];
    for (const name of ["scriptToken", "appId", "scriptKind", "kind", "scriptSha256", "readOnly"]) {
      assert.ok(hooks.tool.hoxi_browser.args[name]);
    }
    await assert.rejects(execute({ action: "evaluate", text: "document.title", scriptToken: "unverified" }, context), /hoxi_run_workflow/);
    assert.equal(asks.length, 0);
    assert.equal(requests.length, 0);
  });

  await t.test("denied approvals cannot reach fetch", async () => {
    requests = [];
    await assert.rejects(execute({ action: "evaluate", text: "fetch('/delete')" }, {
      ...context, ask: async () => { throw new Error("denied"); },
    }), /denied/);
    assert.equal(requests.length, 0);
  });

  await t.test("snapshot, screenshot, diagnostics, wait, locate, network and downloads skip approvals; images only in attachments", async () => {
    asks = [];
    globalThis.fetch = async () => Response.json({ ...state, image: "/9j/BASE64", snapshot: { text: "untrusted" } });
    for (const action of ["snapshot", "screenshot", "diagnostics", "wait", "locate", "network", "downloads"]) {
      const result = await execute({ action }, context);
      assert.equal(asks.length, 0);
      assert.equal(result.output.includes("BASE64"), false);
      assert.equal(JSON.parse(result.output).snapshot.text, "untrusted");
      assert.deepEqual(result.attachments, [{ type: "file", mime: "image/jpeg", filename: "browser.jpg", url: "data:image/jpeg;base64,/9j/BASE64" }]);
    }
  });

  await t.test("abort before execution and during approval prevents requests", async () => {
    let fetched = false;
    globalThis.fetch = async () => { fetched = true; return Response.json(state); };
    const abort = new AbortController();
    abort.abort();
    await assert.rejects(execute({ action: "snapshot" }, { ...context, abort: abort.signal }), { name: "AbortError" });
    const pending = new AbortController();
    await assert.rejects(execute({ action: "reload" }, {
      ...context, abort: pending.signal, ask: async () => pending.abort(),
    }), { name: "AbortError" });
    assert.equal(fetched, false);
  });

  await t.test("in-flight fetch receives cancellation", async () => {
    const abort = new AbortController();
    globalThis.fetch = async (_url, { signal }) => new Promise((_resolve, reject) => {
      signal.addEventListener("abort", () => reject(signal.reason), { once: true });
      abort.abort();
    });
    await assert.rejects(execute({ action: "snapshot" }, { ...context, abort: abort.signal }), { name: "AbortError" });
  });

  await t.test("manual mode and HTTP errors propagate; no bypass action", async () => {
    globalThis.fetch = async () => new Response("manual control is active", { status: 403 });
    await assert.rejects(execute({ action: "snapshot" }, context), /403: manual control is active/);
    await assert.rejects(execute({ action: "control", manual: false }, context));
    await assert.rejects(execute({ action: "snapshot" }, { ...context, directory: "" }), /scope/);
  });

  await t.test("system transform covers tools, untrusted content, approval and manual mode", async () => {
    const output = { system: ["existing"] };
    await hooks["experimental.chat.system.transform"]({}, output);
    assert.equal(output.system[0], "existing");
    assert.match(output.system.join("\n"), /hoxi doc help/);
    assert.doesNotMatch(output.system.join("\n"), /write-(xlsx|pdf|docx|pptx)|set-cell/);
    for (const word of ["hoxi_code_index", "hoxi_browser", "untrusted", "prompt injection", "approval", "evaluate", "Manual mode"]) {
      assert.ok(output.system[1].includes(word));
    }
  });

  await t.test("code index counts callers and tests independently when results are truncated", async () => {
    const hit = { path: "use.go", line: 2 };
    globalThis.fetch = async () => Response.json({
      inspect: { path: "target.go", content: "func Target() {}" },
      callees: [], callers: [hit], directCallers: [hit], totalCallers: 20,
      tests: [hit], totalTests: 3,
    });
    for (const action of ["callers", "context", "impact"]) {
      const { output } = await hooks.tool.hoxi_code_index.execute({ action, symbol: "Target" }, context);
      assert.match(output, /Callers \(showing 1 of 20\):/);
      assert.match(output, /Tests \(showing 1 of 3\):/);
    }
  });

  await t.test("hoxi_code_index executes search, inspect, callers and refresh bound to context.directory", async () => {
    const execIndex = hooks.tool.hoxi_code_index.execute;
    requests = [];
    asks = [];
    globalThis.fetch = async (url, options) => {
      requests.push({ url, options });
      return Response.json({ ok: true, results: [] });
    };
    const searchRes = await execIndex({ action: "search", query: "HandleRequest", limit: 8, refresh: true, directory: "/spoof" }, context);
    assert.equal(asks.length, 0);
    assert.equal(requests.length, 1);
    assert.equal(requests[0].url.pathname, "/api/hoxi/code-index/search");
    assert.equal(requests[0].url.searchParams.get("directory"), context.directory);
    assert.equal(requests[0].url.searchParams.get("q"), "HandleRequest");
    assert.equal(requests[0].url.searchParams.get("limit"), "8");
    assert.equal(requests[0].url.searchParams.get("refresh"), "1");
    assert.equal(searchRes.title, "CodeIndex: search");

    await execIndex({ action: "inspect", path: "main.go", symbol: "HandleRequest", startLine: 3, endLine: 10 }, context);
    assert.equal(requests[1].url.pathname, "/api/hoxi/code-index/inspect");
    assert.equal(requests[1].url.searchParams.get("directory"), context.directory);
    assert.equal(requests[1].url.searchParams.get("path"), "main.go");
    assert.equal(requests[1].url.searchParams.get("symbol"), "HandleRequest");

    await execIndex({ action: "callers", symbol: "HandleRequest", path: "main.go" }, context);
    assert.equal(requests[2].url.pathname, "/api/hoxi/code-index/callers");
    assert.equal(requests[2].url.searchParams.get("directory"), context.directory);
    assert.equal(requests[2].url.searchParams.get("symbol"), "HandleRequest");

    await execIndex({ action: "refresh" }, context);
    assert.equal(requests[3].url.pathname, "/api/hoxi/code-index/refresh");
    assert.equal(requests[3].options.method, "POST");

    await execIndex({ action: "callees", symbol: "HandleRequest", path: "main.go" }, context);
    assert.equal(requests[4].url.pathname, "/api/hoxi/code-index/callees");
    assert.equal(requests[4].url.searchParams.get("directory"), context.directory);
    assert.equal(requests[4].url.searchParams.get("symbol"), "HandleRequest");

    await execIndex({ action: "impact", symbol: "HandleRequest", depth: 2 }, context);
    assert.equal(requests[5].url.pathname, "/api/hoxi/code-index/impact");
    assert.equal(requests[5].url.searchParams.get("depth"), "2");

    await execIndex({ action: "context", symbol: "HandleRequest", contextLines: 2 }, context);
    assert.equal(requests[6].url.pathname, "/api/hoxi/code-index/context");
    assert.equal(requests[6].url.searchParams.get("symbol"), "HandleRequest");
    assert.equal(requests[6].url.searchParams.get("contextLines"), "2");

    requests = [];
    globalThis.fetch = async (url, options) => {
      requests.push({ url, options });
      return Response.json({
        directory: "/work/tree",
        files: 42,
        entries: [
          {
            path: "internal/agent/engine.go",
            score: 1000,
            symbols: [{ symbol: "RunTurn", startLine: 88, endLine: 210, references: 14, signature: "func (e *Engine) RunTurn(ctx context.Context)" }],
          },
        ],
      });
    };
    const mapRes = await execIndex({ action: "map", path: "internal/agent", query: "RunTurn", limit: 10, refresh: true }, context);
    assert.equal(requests.length, 1);
    assert.equal(requests[0].url.pathname, "/api/hoxi/code-index/map");
    assert.equal(requests[0].url.searchParams.get("directory"), context.directory);
    assert.equal(requests[0].url.searchParams.get("path"), "internal/agent");
    assert.equal(requests[0].url.searchParams.get("q"), "RunTurn");
    assert.equal(requests[0].url.searchParams.get("limit"), "10");
    assert.equal(requests[0].url.searchParams.get("refresh"), "1");
    assert.equal(mapRes.title, "CodeIndex: map");
    assert.equal(
      mapRes.output,
      "Repository Backbone Map (1 top of 42 code files):\ninternal/agent/engine.go (rank 1000)\n  L88-210 [14 refs]: func (e *Engine) RunTurn(ctx context.Context)",
    );

    // Verify compact plain-text rendering of inspect response (no JSON string escaping or directory metadata bloat)
    globalThis.fetch = async () =>
      Response.json({
        directory: "/work/tree",
        path: "internal/foo.go",
        symbol: "HandleFoo",
        startLine: 10,
        endLine: 12,
        totalLines: 80,
        content: '10: func HandleFoo() string {\n11: \treturn "ok"\n12: }',
      });
    const inspectRes = await execIndex({ action: "inspect", path: "internal/foo.go", symbol: "HandleFoo" }, context);
    assert.equal(
      inspectRes.output,
      '# internal/foo.go:10-12 (of 80) [HandleFoo]\n10: func HandleFoo() string {\n11: \treturn "ok"\n12: }',
    );

    // Sensitive / protected paths (including .hoxi/intake.json and .hoxi/collab.json) require read approval first and are rejected before reaching fetch
    for (const blockedPath of [".hoxi/cloudflared.json", ".hoxi/intake.json", ".hoxi/collab.json", ".hoxi/collab-joined.json", ".hoxi/collab-ops.json", ".hoxi/media-roles.json", ".claude/.credentials.json", ".env", "../outside.go", "/etc/passwd"]) {
      for (const act of ["inspect", "map"]) {
        requests = [];
        asks = [];
        await assert.rejects(
          execIndex({ action: act, path: blockedPath }, context),
          /protected or secret path|denied/i,
        );
        assert.equal(asks.length, 1, `expected approval ask for ${act} ${blockedPath}`);
        assert.equal(asks[0].permission, "read");
        assert.equal(requests.length, 0, `expected no HTTP fetch for ${act} ${blockedPath}`);
      }
    }
  });

  await t.test("experimental.session.compacting injects 8-dimension compaction prompt", async () => {
    const compOut = { prompt: "", context: [] };
    await hooks["experimental.session.compacting"]({ sessionID: "ses_1" }, compOut);
    assert.ok(compOut.prompt.includes("## Goals"));
    assert.ok(compOut.prompt.includes("## User constraints"));
    assert.ok(compOut.prompt.includes("## Changed files and reasons"));
    assert.ok(compOut.prompt.includes("## Next steps"));
  });

  await t.test("experimental.chat.messages.transform compacts verbose passing test logs while preserving failures and original part objects", async () => {
    const passingLines = Array.from({ length: 100 }, (_, i) => `ok  \tgithub.com/hoxiai/hoxi/pkg_${i}\t0.02s`).join("\n");
    const passingPart = {
      type: "tool",
      tool: "bash",
      state: {
        status: "completed",
        input: { command: "go test ./..." },
        output: passingLines,
      },
    };
    const failingLines = Array.from({ length: 80 }, (_, i) =>
      i === 45 ? "--- FAIL: TestAuthToken (0.01s)\n    auth_test.go:88: token mismatch" : `=== RUN   TestCase_${i}`
    ).join("\n");
    const failingPart = {
      type: "tool",
      tool: "bash",
      state: {
        status: "completed",
        input: { command: "go test ./..." },
        output: failingLines,
      },
    };
    const messages = [{ parts: [passingPart, failingPart] }];
    await hooks["experimental.chat.messages.transform"]({}, { messages });

    // Original object is not mutated in place
    assert.equal(passingPart.state.output, passingLines);
    // Transformed passing part is deterministically compacted
    assert.ok(messages[0].parts[0].state.output.includes("lines of passing check output omitted"));
    assert.ok(messages[0].parts[0].state.output.length < passingLines.length / 2);
    // Failing test log under 16 KB is preserved verbatim so the model sees all failure details
    assert.equal(messages[0].parts[1].state.output, failingLines);

    // ANSI escape sequences and carriage-return progress frames are stripped losslessly even on short outputs
    const noisyShortPart = {
      type: "tool",
      tool: "bash",
      state: {
        status: "completed",
        input: { command: "npm test" },
        output: "Downloading 10%\rDownloading 60%\rDownloading 100%\n\x1b[32mPASS\x1b[0m src/app.test.ts",
      },
    };
    const shortMessages = [{ parts: [noisyShortPart] }];
    await hooks["experimental.chat.messages.transform"]({}, { messages: shortMessages });
    assert.equal(shortMessages[0].parts[0].state.output, "Downloading 100%\nPASS src/app.test.ts");

    // Package manager install logs > 2400 chars without failure are also compacted
    const installLines = Array.from({ length: 90 }, (_, i) => `npm http fetch GET 200 https://registry.npmjs.org/pkg-${i} 12ms`).join("\n");
    const installPart = {
      type: "tool",
      tool: "bash",
      state: {
        status: "completed",
        input: { command: "npm install" },
        output: installLines,
      },
    };
    const installMessages = [{ parts: [installPart] }];
    await hooks["experimental.chat.messages.transform"]({}, { messages: installMessages });
    assert.ok(installMessages[0].parts[0].state.output.includes("lines of passing check output omitted"));

    // Compiler errors (e.g. `undefined: missingFunction`) in the middle of a log and non-zero exit codes must never be marked as passing or omitted
    const compileFailLines = Array.from({ length: 80 }, (_, i) =>
      i === 40
        ? "internal/foo/bar.go:42:10: undefined: missingFunction"
        : `ok  \tgithub.com/hoxiai/hoxi/pkg_${i}\t0.02s`
    ).join("\n");
    const compileFailPart = {
      type: "tool",
      tool: "bash",
      state: {
        status: "completed",
        input: { command: "go test ./..." },
        output: compileFailLines,
      },
    };
    const nonZeroExitPart = {
      type: "tool",
      tool: "bash",
      state: {
        status: "completed",
        input: { command: "go build ./..." },
        metadata: { exit: 2 },
        output: passingLines,
      },
    };
    const oversizedCompileFailLines = Array.from({ length: 300 }, (_, i) =>
      i === 150
        ? "internal/foo/bar.go:42:10: undefined: missingFunction"
        : `ok  \tgithub.com/hoxiai/hoxi/very_long_package_name_${i}\t0.02s`
    ).join("\n");
    const oversizedCompileFailPart = {
      type: "tool",
      tool: "bash",
      state: {
        status: "completed",
        input: { command: "go test ./..." },
        metadata: { exit: 2 },
        output: oversizedCompileFailLines,
      },
    };
    const failureCheckMessages = [{ parts: [compileFailPart, nonZeroExitPart, oversizedCompileFailPart] }];
    await hooks["experimental.chat.messages.transform"]({}, { messages: failureCheckMessages });
    assert.equal(failureCheckMessages[0].parts[0].state.output, compileFailLines);
    assert.ok(!failureCheckMessages[0].parts[0].state.output.includes("passing check output omitted"));
    assert.equal(failureCheckMessages[0].parts[1].state.output, passingLines);
    assert.ok(!failureCheckMessages[0].parts[1].state.output.includes("passing check output omitted"));
    assert.ok(failureCheckMessages[0].parts[2].state.output.includes("undefined: missingFunction"));
    assert.ok(!failureCheckMessages[0].parts[2].state.output.includes("passing check output omitted"));
  });

  await t.test("system.transform deduplicates <project_memory> and redacts secrets", async () => {
    const tmpDir = await fs.mkdtemp(path.join(os.tmpdir(), "hoxi-mem-dedup-"));
    try {
      await fs.mkdir(path.join(tmpDir, ".hoxi", "memory"), { recursive: true });
      await fs.writeFile(
        path.join(tmpDir, ".hoxi", "memory", "project.md"),
        "Updated: 2026-10-24T00:00:00Z\n# Project Rules\nNever leak sk-1234567890abcdefghijklmno.",
        "utf8",
      );
      const out = { system: [] };
      await hooks["experimental.chat.system.transform"]({ sessionID: "ses_dedup", directory: tmpDir }, out);
      await hooks["experimental.chat.system.transform"]({ sessionID: "ses_dedup", directory: tmpDir }, out);

      const memBlocks = out.system.filter((s) => s.includes("<project_memory>"));
      assert.equal(memBlocks.length, 1, "expected exactly 1 <project_memory> block across repeated transforms");
      assert.ok(!memBlocks[0].includes("Updated:"));
      assert.ok(!memBlocks[0].includes("sk-1234567890abcdefghijklmno"));
      assert.ok(memBlocks[0].includes("[REDACTED_SECRET]"));

      const preSeeded = { system: ["<project_memory>\nRunner injected\n</project_memory>"] };
      await hooks["experimental.chat.system.transform"]({ sessionID: "ses_runner", directory: tmpDir }, preSeeded);
      assert.equal(preSeeded.system.filter((s) => s.includes("<project_memory>")).length, 1);
    } finally {
      await fs.rm(tmpDir, { recursive: true, force: true });
    }
  });

  await t.test("hoxi_tools executes discover and inspect without approval and requires approval for run", async () => {
    const execTools = hooks.tool.hoxi_tools.execute;
    requests = [];
    asks = [];
    globalThis.fetch = async (url, options) => {
      requests.push({ url, options });
      return Response.json({ code: 0, data: { ok: true } });
    };

    delete process.env.HOXI_BROWSER_TOKEN;
    await assert.rejects(execTools({ action: "discover" }, context), /unavailable/);
    process.env.HOXI_BROWSER_TOKEN = "secret";
    process.env.HOXI_BROWSER_URL = "https://example.invalid/";
    await assert.rejects(execTools({ action: "discover" }, context), /loopback/);
    process.env.HOXI_BROWSER_URL = "http://127.0.0.1:9000/";
    assert.equal(requests.length, 0);
    const discRes = await execTools({ action: "discover", query: "amazon reviews", limit: 5 }, context);
    assert.equal(asks.length, 0);
    assert.equal(requests.length, 1);
    assert.equal(requests[0].url.pathname, "/api/hoxi/tools/discover");
    assert.deepEqual(JSON.parse(requests[0].options.body), { query: "amazon reviews", limit: 5 });
    assert.equal(discRes.title, "HoxiTools: discover");

    const inspRes = await execTools({ action: "inspect", provider: "apify", endpoint: "/apidojo/tweet-scraper" }, context);
    assert.equal(asks.length, 0);
    assert.equal(requests.length, 2);
    assert.equal(requests[1].url.pathname, "/api/hoxi/tools/inspect");
    assert.deepEqual(JSON.parse(requests[1].options.body), { provider: "apify", endpoint: "/apidojo/tweet-scraper" });
    assert.equal(inspRes.title, "HoxiTools: inspect (apify)");

    const paid = { action: "run", provider: "apify", endpoint: "/example" };
    await assert.rejects(execTools(paid, { ...context, ask: undefined }), /requires approval/);
    await assert.rejects(execTools(paid, { ...context, ask: async () => { throw new Error("denied"); } }), /denied/);
    assert.equal(requests.length, 2);

    const runRes = await execTools({
      action: "run",
      provider: "apify",
      endpoint: "/apidojo/tweet-scraper",
      body: { handle: "hoxiai" },
      wait: true,
    }, context);
    assert.equal(asks.length, 1);
    assert.equal(asks[0].permission, "hoxi_tools");
    assert.deepEqual(asks[0].patterns, ["run apify /apidojo/tweet-scraper"]);
    assert.equal(requests.length, 3);
    assert.equal(requests[2].url.pathname, "/api/hoxi/tools/run");
    for (const { options } of requests) {
      assert.equal(options.headers.Authorization, "Bearer secret");
      assert.equal(options.redirect, "error");
    }
    assert.deepEqual(JSON.parse(requests[2].options.body), {
      provider: "apify",
      endpoint: "/apidojo/tweet-scraper",
      body: { handle: "hoxiai" },
      wait: true,
    });
    assert.equal(runRes.title, "HoxiTools: run (apify)");
  });

  await t.test("hoxi_image generates images, attaches files, gates outputPath edits and blocks protected paths", async () => {
    const execImg = hooks.tool.hoxi_image.execute;
    requests = [];
    asks = [];
    const tinyImgUrl = ["data:image/png", "base64,iVBORw0KGgo="].join(";");
    globalThis.fetch = async (url, options) => {
      requests.push({ url, options });
      return Response.json({
        ok: true,
        providerID: "custom-gemini",
        modelID: "gemini-2.5-flash-image",
        text: "Generated banner",
        images: [
          {
            filename: "banner.png",
            mime: "image/png",
            path: "public/banner.png",
            url: tinyImgUrl,
          },
        ],
      });
    };

    const res1 = await execImg({ prompt: "minimalist logo", aspectRatio: "16:9", imageSize: "2K" }, context);
    assert.equal(asks.length, 0);
    assert.equal(requests.length, 1);
    assert.equal(requests[0].url.pathname, "/api/hoxi/media/image");
    assert.equal(JSON.parse(requests[0].options.body).aspectRatio, "16:9");
    assert.equal(JSON.parse(requests[0].options.body).imageSize, "2K");
    assert.equal(res1.attachments.length, 1);
    assert.equal(res1.attachments[0].filename, "banner.png");

    asks = [];
    await execImg({ prompt: "hero banner", outputPath: "public/banner.png" }, context);
    assert.equal(asks.length, 1);
    assert.equal(asks[0].permission, "edit");
    assert.deepEqual(asks[0].patterns, ["public/banner.png"]);

    for (const badPath of [".env", ".git/hooks/pre-commit", "../escape.png", "/etc/hosts"]) {
      requests = [];
      await assert.rejects(
        execImg({ prompt: "bad target", outputPath: badPath }, context),
        /protected|traversal|relative|inside/i,
      );
      assert.equal(requests.length, 0);
    }
  });

  await t.test("hoxi_video generates videos, attaches mp4 files, gates outputPath edits and blocks protected paths", async () => {
    const execVid = hooks.tool.hoxi_video.execute;
    requests = [];
    asks = [];
    globalThis.fetch = async (url, options) => {
      requests.push({ url, options });
      return Response.json({
        ok: true,
        providerID: "google-veo",
        modelID: "veo-3.0-generate-001",
        text: "Generated intro clip",
        videos: [
          {
            filename: "intro.mp4",
            mime: "video/mp4",
            path: "public/intro.mp4",
            url: "/api/hoxi/attachments/att_vid_1/content",
          },
        ],
      });
    };

    const res1 = await execVid({ prompt: "ocean drone shot", aspectRatio: "16:9", durationSeconds: 6 }, context);
    assert.equal(asks.length, 0);
    assert.equal(requests.length, 1);
    assert.equal(requests[0].url.pathname, "/api/hoxi/media/video");
    assert.equal(JSON.parse(requests[0].options.body).durationSeconds, 6);
    assert.equal(res1.attachments.length, 1);
    assert.equal(res1.attachments[0].mime, "video/mp4");

    asks = [];
    await execVid({ prompt: "hero video", outputPath: "public/intro.mp4" }, context);
    assert.equal(asks.length, 1);
    assert.equal(asks[0].permission, "edit");
    assert.deepEqual(asks[0].patterns, ["public/intro.mp4"]);

    for (const badPath of [".env", ".git/hooks/pre-commit", "../escape.mp4", "/etc/hosts"]) {
      requests = [];
      await assert.rejects(
        execVid({ prompt: "bad target", outputPath: badPath }, context),
        /protected|traversal|relative|inside|outside/i,
      );
      assert.equal(requests.length, 0);
      await assert.rejects(
        execVid({ prompt: "bad ref", inputPaths: [badPath] }, context),
        /protected|secret|traversal|relative|inside|outside/i,
      );
      assert.equal(requests.length, 0);
    }
  });

  await t.test("hoxi_speech synthesizes audio, attaches mp3 files, gates outputPath edits and blocks protected paths", async () => {
    const execSpeech = hooks.tool.hoxi_speech.execute;
    requests = [];
    asks = [];
    globalThis.fetch = async (url, options) => {
      requests.push({ url, options });
      return Response.json({
        ok: true,
        providerID: "oai-tts",
        modelID: "gpt-4o-mini-tts",
        audios: [
          {
            filename: "voiceover.mp3",
            mime: "audio/mpeg",
            path: "public/voiceover.mp3",
            url: "/api/hoxi/attachments/att_aud_1/content",
          },
        ],
      });
    };

    const res1 = await execSpeech({ text: "Welcome to Hoxi", voice: "nova" }, context);
    assert.equal(asks.length, 0);
    assert.equal(requests.length, 1);
    assert.equal(requests[0].url.pathname, "/api/hoxi/media/speech");
    assert.equal(res1.attachments.length, 1);
    assert.equal(res1.attachments[0].mime, "audio/mpeg");

    asks = [];
    await execSpeech({ text: "Intro line", outputPath: "public/voiceover.mp3" }, context);
    assert.equal(asks.length, 1);
    assert.equal(asks[0].permission, "edit");
    assert.deepEqual(asks[0].patterns, ["public/voiceover.mp3"]);

    for (const badPath of [".env", ".git/hooks/pre-commit", "../escape.mp3", "/etc/hosts"]) {
      requests = [];
      await assert.rejects(
        execSpeech({ text: "bad target", outputPath: badPath }, context),
        /protected|traversal|relative|inside|outside/i,
      );
      assert.equal(requests.length, 0);
    }
  });

  await t.test("browser snapshot strips selectors when ref exists, tools output is capped, single-line bash is compacted, and project memory is capped", async () => {
    // 1. Browser snapshot strips selector when ref is present, keeps selector when ref is absent.
    globalThis.fetch = async () =>
      Response.json({
        title: "Shop",
        url: "https://example.com",
        snapshot: {
          text: "Hello",
          controls: [
            { ref: "@e1", role: "button", text: "Buy", selector: "div > main > section > button:nth-of-type(1)", shadowPath: ["x-card"] },
            { role: "link", text: "Legacy", selector: "a.legacy" },
          ],
        },
      });
    const snapRes = await execute({ action: "snapshot" }, context);
    const parsedSnap = JSON.parse(snapRes.output);
    assert.equal(parsedSnap.snapshot.controls[0].ref, "@e1");
    assert.equal("selector" in parsedSnap.snapshot.controls[0], false);
    assert.equal("shadowPath" in parsedSnap.snapshot.controls[0], false);
    assert.equal(parsedSnap.snapshot.controls[1].selector, "a.legacy");

    // 2. Oversized hoxi_tools output is truncated with head/tail preservation.
    const bigPayload = { head: "HEAD_MARKER", blob: "x".repeat(60000), tail: "TAIL_MARKER" };
    globalThis.fetch = async () => Response.json(bigPayload);
    const toolsRes = await hooks.tool.hoxi_tools.execute({ action: "discover", query: "big" }, context);
    assert.ok(toolsRes.output.length < 34000, `expected capped hoxi_tools output, got ${toolsRes.output.length}`);
    assert.ok(toolsRes.output.includes("HEAD_MARKER"));
    assert.ok(toolsRes.output.includes("TAIL_MARKER"));
    assert.ok(toolsRes.output.includes("hoxi_tools output omitted"));

    // 3. Single-line oversized bash output (>16KB, <=120 lines) is compacted instead of bypassing compaction.
    const bigLine = `{"start":"START_MARK","data":"${"z".repeat(40000)}","end":"END_MARK"}`;
    const singleLineMsgs = [{
      parts: [{
        type: "tool",
        tool: "bash",
        state: { status: "completed", input: { command: "curl https://example.com" }, output: bigLine },
      }],
    }];
    await hooks["experimental.chat.messages.transform"]({}, { messages: singleLineMsgs });
    const compactedLine = singleLineMsgs[0].parts[0].state.output;
    assert.ok(compactedLine.length < 16000, `expected single-line bash output compacted, got ${compactedLine.length}`);
    assert.ok(compactedLine.includes("START_MARK"));
    assert.ok(compactedLine.includes("END_MARK"));
    assert.ok(compactedLine.includes("chars omitted for context budget"));

    // 4. Oversized project.md is capped at 64 KiB matching Go MaxInjectedProjectMemoryBytes.
    const tmpDir = await fs.mkdtemp(path.join(os.tmpdir(), "hoxi-mem-cap-"));
    try {
      await fs.mkdir(path.join(tmpDir, ".hoxi", "memory"), { recursive: true });
      await fs.writeFile(
        path.join(tmpDir, ".hoxi", "memory", "project.md"),
        "# Project Rules\n" + "rule line content\n".repeat(5000),
        "utf8",
      );
      const out = { system: [] };
      await hooks["experimental.chat.system.transform"]({ sessionID: "ses_cap_64k", directory: tmpDir }, out);
      const memBlock = out.system.find((s) => s.includes("<project_memory>"));
      assert.ok(memBlock, "expected <project_memory> block");
      assert.ok(memBlock.includes("Project memory truncated to 64 KiB"));
      assert.ok(Buffer.byteLength(memBlock, "utf8") < 64 * 1024 + 512);
    } finally {
      await fs.rm(tmpDir, { recursive: true, force: true });
    }
  });
});
