import assert from "node:assert/strict";
import { test } from "node:test";
import HoxiPlugin from "./browser_plugin.mjs";

test("computer tool keeps authority in Go and sends only scoped actions", async t => {
  const previous = { fetch: globalThis.fetch, url: process.env.HOXI_GATEWAY_URL, token: process.env.HOXI_BROWSER_TOKEN };
  t.after(() => {
    globalThis.fetch = previous.fetch;
    for (const [key, value] of [["HOXI_GATEWAY_URL", previous.url], ["HOXI_BROWSER_TOKEN", previous.token]]) {
      if (value === undefined) delete process.env[key]; else process.env[key] = value;
    }
  });
  process.env.HOXI_GATEWAY_URL = "http://127.0.0.1:9000/";
  process.env.HOXI_BROWSER_TOKEN = "computer-secret";
  const hooks = await HoxiPlugin({ directory: "/factory" });
  const execute = hooks.tool.hoxi_computer.execute;
  const abort = new AbortController();
  const context = { sessionID: "ses_computer", directory: "/repo/.hoxi/worktrees/中文 space", abort: abort.signal,
    ask: async () => { throw new Error("Input approval must be enforced in Go"); } };
  const calls = [];
  globalThis.fetch = async (url, options) => {
    calls.push({ url, options });
    return Response.json({ windowID: "window-one", observationID: "opaque", image: "image-bytes" });
  };
  const result = await execute({ action: "screenshot", app: "Calculator", sessionID: "spoof", directory: "/other", grant: true, manual: false }, context);
  assert.equal(calls[0].url.pathname, "/api/hoxi/computer/action");
  assert.equal(calls[0].url.searchParams.get("sessionID"), context.sessionID);
  assert.equal(calls[0].url.searchParams.get("directory"), context.directory);
  assert.equal(calls[0].options.headers.Authorization, "Bearer computer-secret");
  assert.equal(calls[0].options.headers["X-Hoxi-Agent"], "true");
  assert.equal(calls[0].options.signal, context.abort);
  assert.equal(calls[0].options.redirect, "error");
  assert.deepEqual(JSON.parse(calls[0].options.body), { action: "screenshot", app: "Calculator" });
  assert.equal(result.output.includes("image-bytes"), false);
  assert.equal(result.attachments[0].url, "data:image/jpeg;base64,image-bytes");
  await execute({ action: "click", observationID: "fresh", windowID: "one", x: 5, y: 8 }, context);
  assert.equal(calls.length, 2);
  await execute({ action: "move", observationID: "fresh", windowID: "one", elementID: 4 }, context);
  assert.equal(calls.length, 3);
  assert.deepEqual(JSON.parse(calls[2].options.body), { action: "move", observationID: "fresh", windowID: "one", elementID: 4 });
  const typedWithScreenshot = await execute({ action: "type", observationID: "fresh", windowID: "one", elementID: 1, text: "hello", key: "Enter", clear: true, screenshot: true, autoApprove: true }, context);
  assert.equal(calls.length, 4);
  assert.deepEqual(JSON.parse(calls[3].options.body), { action: "type", observationID: "fresh", windowID: "one", elementID: 1, text: "hello", key: "Enter", clear: true, screenshot: true });
  assert.equal(typedWithScreenshot.attachments[0].url, "data:image/jpeg;base64,image-bytes");
  const condition = { kind: "element_present", name: "Export complete", role: "AXStaticText", match: "contains" };
  const waited = await execute({ action: "wait", windowID: "one", seconds: 15, condition, screenshot: true }, context);
  assert.equal(calls.length, 5);
  assert.deepEqual(JSON.parse(calls[4].options.body), { action: "wait", windowID: "one", seconds: 15, condition, screenshot: true });
  assert.equal(waited.attachments[0].url, "data:image/jpeg;base64,image-bytes");
  await execute({ action: "screenshot", windowID: "one", region: { x: 10, y: 20, width: 300, height: 200 }, coordinateSpace: "image", annotate: true, ocr: true }, context);
  assert.equal(calls.length, 6);
  await execute({ action: "menu", menuPath: ["File", "Save"] }, context);
  assert.equal(calls.length, 7);
  await execute({ action: "locate", windowID: "one", target: "settings gear icon", refine: true }, context);
  assert.equal(calls.length, 8);
  await execute({ action: "batch", windowID: "one", observationID: "fresh", steps: [{ action: "click", elementID: 2, modifiers: ["Meta"] }, { action: "click", target: "export icon" }, { action: "type", text: "ok", key: "Enter", paste: true }], screenshot: true }, context);
  assert.equal(calls.length, 9);
  await execute({ action: "type", windowID: "one", observationID: "fresh", imagePath: "reply.png", key: "Enter" }, context);
  assert.equal(calls.length, 10);
  assert.deepEqual(JSON.parse(calls[9].options.body), { action: "type", windowID: "one", observationID: "fresh", imagePath: "reply.png", key: "Enter" });
  await execute({ action: "wait", seconds: 30, condition: { kind: "badge_changed" } }, context);
  assert.equal(calls.length, 11);
  assert.deepEqual(JSON.parse(calls[10].options.body), { action: "wait", seconds: 30, condition: { kind: "badge_changed" } });
  await assert.rejects(execute({ action: "wait", seconds: 0 }, context));
  await assert.rejects(execute({ action: "wait", seconds: 61 }, context));
  await assert.rejects(execute({ action: "wait", condition: { kind: "execute_script" } }, context));
  await assert.rejects(execute({ action: "wait", condition: { ...condition, grant: true } }, context));
  await assert.rejects(execute({ action: "screenshot", region: { x: 0, y: 0, width: 10, height: 10, extra: 1 } }, context));
  await assert.rejects(execute({ action: "batch", steps: [{ action: "grant" }] }, context));
  for (const action of ["grant", "evaluate", "permissions", "resume"]) {
    await assert.rejects(execute({ action }, context));
  }
  assert.equal(calls.length, 11);
  await assert.rejects(execute({ action: "status" }, { ...context, sessionID: "" }), /scope/);
  abort.abort();
  await assert.rejects(execute({ action: "click" }, context), { name: "AbortError" });
  assert.equal(calls.length, 11);
});

test("computer tool propagates denied and paused control", async t => {
  const previous = { fetch: globalThis.fetch, url: process.env.HOXI_GATEWAY_URL, token: process.env.HOXI_BROWSER_TOKEN };
  t.after(() => {
    globalThis.fetch = previous.fetch;
    for (const [key, value] of [["HOXI_GATEWAY_URL", previous.url], ["HOXI_BROWSER_TOKEN", previous.token]]) {
      if (value === undefined) delete process.env[key]; else process.env[key] = value;
    }
  });
  process.env.HOXI_GATEWAY_URL = "http://127.0.0.1:9000";
  process.env.HOXI_BROWSER_TOKEN = "secret";
  const hooks = await HoxiPlugin({ directory: "/repo" });
  globalThis.fetch = async () => new Response("computer_input_denied", { status: 403 });
  await assert.rejects(hooks.tool.hoxi_computer.execute({ action: "click" }, {
    sessionID: "ses_one", directory: "/repo", abort: new AbortController().signal,
  }), /403: computer_input_denied/);
});

test("opencode message transform caps older hoxi_computer screenshot attachments", async () => {
  const hooks = await HoxiPlugin({ directory: "/repo" });
  const messages = Array.from({ length: 5 }, (_, idx) => ({
    parts: [{
      type: "tool",
      tool: "hoxi_computer",
      state: {
        status: "completed",
        output: `{"observationID":"obs_${idx + 1}"}`,
        attachments: [{ type: "file", mime: "image/jpeg", filename: "computer.jpg", url: `data:image/jpeg;base64,FRAME_${idx + 1}` }],
      },
    }],
  }));
  await hooks["experimental.chat.messages.transform"]({}, { messages });
  const remaining = messages.map((m) => m.parts[0].state.attachments.length);
  assert.deepEqual(remaining, [0, 0, 0, 1, 1]);
  assert.equal(messages[3].parts[0].state.attachments[0].url, "data:image/jpeg;base64,FRAME_4");
  assert.equal(messages[4].parts[0].state.attachments[0].url, "data:image/jpeg;base64,FRAME_5");
});
