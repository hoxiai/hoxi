import { isSafeNonHttpLinkHref } from "../components/timeline/MarkdownInline";
import {
  collectPendingCollabProjects, countPendingCollabForProject, countPendingCollabTotal,
  isAnyPortalMode, registerExternalPortalDetector, registerPendingCollabSource,
} from "../store/workspace";
import { assertEqual, assertTrue, describe, it } from "./test-harness";

describe("host portal boundaries", () => {
  it("blocks unsafe markdown link schemes while allowing anchors and mailto/tel", () => {
    assertTrue(isSafeNonHttpLinkHref("#section-1"));
    assertTrue(isSafeNonHttpLinkHref("mailto:qa@example.com"));
    assertTrue(isSafeNonHttpLinkHref("tel:+8613800138000"));
    assertEqual(isSafeNonHttpLinkHref("#"), false);
    assertEqual(isSafeNonHttpLinkHref(""), false);
    assertEqual(isSafeNonHttpLinkHref("javascript:alert(1)"), false);
    assertEqual(isSafeNonHttpLinkHref("JavaScript:prompt(1)"), false);
    assertEqual(isSafeNonHttpLinkHref("vbscript:msgbox(1)"), false);
    assertEqual(isSafeNonHttpLinkHref("data:text/html,<script>alert(1)</script>"), false);
  });

  it("has no implicit collaborators and releases registered views and counts", () => {
    assertEqual(isAnyPortalMode(), false);
    assertEqual(countPendingCollabTotal(), 0);
    const stop = registerExternalPortalDetector(() => true);
    const detach = registerPendingCollabSource("test", {
      countForProject: (dir) => dir === "/repo" ? 1 : 0,
      totalCount: () => 1,
      projects: () => [{ directory: "/repo/", count: 1 }],
    });
    try {
      assertTrue(isAnyPortalMode());
      assertEqual(collectPendingCollabProjects()[0].directory, "/repo");
      assertEqual(countPendingCollabForProject("/repo"), 1);
    } finally {
      stop();
      detach();
    }
    assertEqual(isAnyPortalMode(), false);
    assertEqual(collectPendingCollabProjects().length, 0);
    assertEqual(countPendingCollabTotal(), 0);
  });
});
