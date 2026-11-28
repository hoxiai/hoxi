import { test } from "node:test";
import assert from "node:assert/strict";
import { clearDiagnostics, deleteTabDiagnostics, diagnosticURL, getDiagnostics, observeDiagnostics } from "./diagnostics.js";

test("diagnostics bound their records and redact URL credentials, queries and fragments", () => {
  assert.equal(diagnosticURL("https://user:secret@example.com/path?token=secret#private"), "https://example.com/path");
  assert.equal(diagnosticURL("file:///private/secret"), "");
  const link = { tabID: 42 };
  observeDiagnostics(link, "Network.requestWillBeSent", { requestId: "one", request: { url: "https://example.com/api?token=secret" } }, 42);
  observeDiagnostics(link, "Network.loadingFailed", { requestId: "one", errorText: "page text secret net::ERR_CONNECTION_REFUSED" }, 42);
  assert.equal(getDiagnostics(link, 42)[0].message, "net::ERR_CONNECTION_REFUSED");
  assert.equal(getDiagnostics(link, 42)[0].url, "https://example.com/api");
  assert.equal(link.diagnosticRequests.get(42).size, 0);
  observeDiagnostics(link, "Runtime.consoleAPICalled", { type: "log", args: [{ type: "string", value: "ignored" }] }, 42);
  assert.equal(getDiagnostics(link, 42).length, 1);
  for (let i = 0; i < 120; i++) observeDiagnostics(link, "Runtime.consoleAPICalled", { type: "error", args: [{ type: "string", value: "x".repeat(5000) }] }, 42);
  assert.equal(getDiagnostics(link, 42).length, 100);
  assert.ok(getDiagnostics(link, 42).every(item => item.message.length <= 2048));
});

test("diagnostics and diagnosticRequests are isolated per tabId", () => {
  const link = { tabID: 10 };
  observeDiagnostics(link, "Network.requestWillBeSent", { requestId: "req-1", request: { url: "https://tab10.example/a?secret=1" } }, 10);
  observeDiagnostics(link, "Network.requestWillBeSent", { requestId: "req-1", request: { url: "https://tab20.example/b?secret=2" } }, 20);
  observeDiagnostics(link, "Network.loadingFailed", { requestId: "req-1", errorText: "net::ERR_TIMED_OUT" }, 10);
  observeDiagnostics(link, "Runtime.consoleAPICalled", { type: "error", args: [{ type: "string", value: "tab20 error" }] }, 20);

  assert.equal(getDiagnostics(link, 10).length, 1);
  assert.equal(getDiagnostics(link, 10)[0].url, "https://tab10.example/a");
  assert.equal(link.diagnosticRequests.get(10).size, 0);
  assert.equal(link.diagnosticRequests.get(20).get("req-1"), "https://tab20.example/b");

  assert.equal(getDiagnostics(link, 20).length, 1);
  assert.equal(getDiagnostics(link, 20)[0].message, "tab20 error");

  clearDiagnostics(link, 20);
  assert.equal(getDiagnostics(link, 20).length, 0);
  assert.equal(getDiagnostics(link, 10).length, 1);

  deleteTabDiagnostics(link, 10);
  assert.equal(getDiagnostics(link, 10).length, 0);
  assert.equal(link.diagnostics.has(10), false);
  assert.equal(link.diagnosticRequests.has(10), false);
  assert.equal(link.diagnosticRequests.has(20), true);
});
