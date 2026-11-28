import { test } from "node:test";
import assert from "node:assert/strict";
import {
  beginNavigation,
  cachedNavigationState,
  deleteTabNavigation,
  finishNavigationCommand,
  getNavigation,
  observeNavigation,
  setTabMainFrame,
  stopNavigation,
} from "./navigation.js";

test("navigation state keeps stopped/replaced jobs and main-document errors separate", () => {
  const link = { tabID: 42, mainFrame: "main" };
  const old = beginNavigation(link, "https://one.example");
  beginNavigation(link, "https://two.example");
  finishNavigationCommand(link, old, null, new Error("old failure"));
  assert.equal(getNavigation(link, 42).status, "loading");
  observeNavigation(link, "Network.requestWillBeSent", { frameId: "child", type: "Document", requestId: "iframe", request: { url: "https://child.example" } });
  observeNavigation(link, "Network.loadingFailed", { requestId: "iframe", errorText: "net::ERR_FAILED" });
  assert.equal(getNavigation(link, 42).status, "loading");
  observeNavigation(link, "Network.requestWillBeSent", { frameId: "main", type: "Document", requestId: "doc", request: { url: "https://two.example" } });
  observeNavigation(link, "Network.responseReceived", { requestId: "doc", response: { status: 503 } });
  observeNavigation(link, "Network.loadingFinished", { requestId: "doc" });
  observeNavigation(link, "Page.loadEventFired", {});
  assert.equal(getNavigation(link, 42).status, "failed");
  assert.equal(getNavigation(link, 42).httpStatus, 503);
  stopNavigation(link);
  finishNavigationCommand(link, old, null, new Error("failed later"));
  observeNavigation(link, "Network.loadingFailed", { requestId: "doc", errorText: "net::ERR_ABORTED" });
  assert.equal(cachedNavigationState(link).navigation.status, "stopped");
  assert.equal(cachedNavigationState(link).tabs[0].id, "42");
});

test("navigation errors expose a fixed label or a network code, without page text", () => {
  const link = { tabID: 42 };
  let generation = beginNavigation(link, "https://example.com");
  finishNavigationCommand(link, generation, null, new Error("https://secret.example/credential page controlled text"));
  assert.equal(getNavigation(link, 42).error, "navigation_failed");
  generation = beginNavigation(link, "https://example.com");
  finishNavigationCommand(link, generation, { errorText: "net::ERR_NAME_NOT_RESOLVED" });
  assert.equal(getNavigation(link, 42).error, "net::ERR_NAME_NOT_RESOLVED");
});

test("navigation state and mainFrame updates are scoped per tabId", () => {
  const link = {
    tabID: 10,
    mainFrame: "frame-10",
    tabs: new Map([
      [10, { id: "10", title: "Tab 10", url: "https://a.example", mainFrame: "frame-10" }],
      [20, { id: "20", title: "Tab 20", url: "https://b.example", mainFrame: "frame-20" }],
    ]),
  };
  setTabMainFrame(link, 10, "frame-10");
  setTabMainFrame(link, 20, "frame-20");

  beginNavigation(link, "https://a.example/slow", 10);
  assert.equal(getNavigation(link, 10).status, "loading");
  assert.equal(getNavigation(link, 20).status, "ready");

  // Switching to tab 20 does not leak tab 10's loading state.
  link.tabID = 20;
  link.mainFrame = "frame-20";
  const tab20State = cachedNavigationState(link, 20);
  assert.equal(tab20State.tabID, "20");
  assert.equal(tab20State.url, "https://b.example");
  assert.equal(tab20State.navigation.status, "ready");

  // Background events on tab 10 update tab 10 only and do not overwrite active tab 20's mainFrame.
  observeNavigation(link, "Page.frameNavigated", { frame: { id: "frame-10-v2", url: "https://a.example/done" } }, 10);
  observeNavigation(link, "Network.requestWillBeSent", { frameId: "frame-10-v2", type: "Document", requestId: "doc-10", request: { url: "https://a.example/done" } }, 10);
  observeNavigation(link, "Network.responseReceived", { requestId: "doc-10", response: { status: 200 } }, 10);
  observeNavigation(link, "Network.loadingFinished", { requestId: "doc-10" }, 10);
  observeNavigation(link, "Page.loadEventFired", {}, 10);

  assert.equal(link.mainFrame, "frame-20");
  assert.equal(link.tabs.get(10).mainFrame, "frame-10-v2");
  assert.equal(getNavigation(link, 10).status, "ready");
  assert.equal(getNavigation(link, 10).url, "https://a.example/done");
  assert.equal(getNavigation(link, 20).status, "ready");

  deleteTabNavigation(link, 10);
  assert.equal(link.navigations.has(10), false);
  assert.equal(link.navigations.has(20), true);
});
