import { render } from "solid-js/web";
import { assertEqual, assertTrue } from "./test-harness";

// Set the URL before importing the application: portal detection must run
// before the first desktop effect, even in the build without the extension.
export async function runBrowserTest(): Promise<string[]> {
  const token = "hqa_" + "abc123ef".repeat(8);
  const oldURL = location.href;
  const oldFetch = window.fetch;
  const originalES = window.EventSource;
  let source: FakeSource | undefined;
  class FakeSource {
    onerror?: () => void;
    onmessage?: (message: { data: string }) => void;
    closed = false;
    constructor(public url: string) { source = this; }
    close() { this.closed = true; }
  }
  let status = 200;
  const calls: string[] = [];
  const root = document.createElement("div");
  document.body.append(root);
  let dispose: (() => void) | undefined;
  const waitFor = async (text: string) => {
    for (let i = 0; i < 250 && !root.textContent?.includes(text); i++) {
      await new Promise((resolve) => setTimeout(resolve, 20));
    }
    assertTrue(Boolean(root.textContent?.includes(text)), `missing ${text}: ${root.textContent?.slice(0, 80)}`);
  };
  try {
    history.replaceState(null, "", `/qa/${token}`);
    Object.assign(window, { EventSource: FakeSource });
    window.fetch = async (input, init) => {
      const path = String(input);
      calls.push(path);
      if (path === "/api/hoxi/intake/portal/info") {
        const headers = new Headers(init?.headers);
        assertEqual(headers.get("X-Hoxi-Intake-Token"), token);
        assertEqual(headers.has("X-Hoxi-Token"), false);
        if (status !== 200) return new Response("unavailable", { status });
        return Response.json({ projectName: "Portal fixture", label: "Old link", tasks: [] });
      }
      return Response.json({});
    };
    const { default: App } = await import("../App");
    const { surfaceExtension } = await import("../components/layout/surface-extension");
    const { t } = await import("../i18n");
    dispose = render(() => <App />, root);
    if (surfaceExtension.enabled) {
      await waitFor("Portal fixture");
      assertEqual(source?.url, `/api/hoxi/intake/portal/stream?token=${token}`);
      status = 401;
      source?.onerror?.();
      await waitFor(t("tasks.portalInvalidTitle"));
      assertEqual(source?.closed, true);
      assertEqual(root.textContent?.includes("Portal fixture"), false);
      assertEqual(calls.filter((url) => url.includes("/intake/portal/info")).length, 2);
      dispose();
      status = 200;
      dispose = render(() => <App />, root);
      await waitFor("Portal fixture");
      const previous = source;
      status = 503;
      source?.onerror?.();
      await waitFor("unavailable");
      assertEqual(root.textContent?.includes("Portal fixture"), false);
      assertEqual(root.textContent?.includes(t("tasks.portalInvalidTitle")), false);
      status = 200;
      for (let i = 0; i < 200 && previous === source; i++) await new Promise((resolve) => setTimeout(resolve, 20));
      assertTrue(previous !== source, "a transient relay outage must allow reconnection");
      source?.onmessage?.({ data: JSON.stringify({ type: "connected" }) });
      await waitFor("Portal fixture");
      const before = calls.length;
      status = 503;
      source?.onmessage?.({ data: JSON.stringify({ type: "revoked" }) });
      source?.onerror?.();
      await waitFor(t("tasks.portalInvalidTitle"));
      assertEqual(source?.closed, true);
      assertEqual(calls.length, before, "revocation must not revalidate against an unmapped token");
    } else {
      await waitFor(t("tasks.portalInvalidTitle"));
      assertEqual(source, undefined);
      assertEqual(calls.some((url) => url.includes("/intake/")), false);
    }
    assertEqual(calls.some((url) => url.includes("/bootstrap") || url.includes("/sessions")), false);
    return [surfaceExtension.enabled ? "A legacy QA URL opens only the portal and clears on revocation" : "A QA URL cannot bootstrap a standalone desktop"];
  } finally {
    dispose?.();
    root.remove();
    history.replaceState(null, "", oldURL);
    Object.assign(window, { fetch: oldFetch, EventSource: originalES });
  }
}
