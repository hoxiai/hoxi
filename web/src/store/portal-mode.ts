// Even without a portal renderer, legacy tester URLs must never activate
// desktop actions. The host reserves the namespace but never parses tokens.
const onTesterRoute = () => typeof window !== "undefined" && /^\/qa(?:\/|$)/.test(window.location.pathname);
const startedOnTesterRoute = onTesterRoute();

export function isTesterPortalMode(): boolean {
  return startedOnTesterRoute || onTesterRoute();
}

const externalPortalDetectors = new Set<() => boolean>();

export function registerExternalPortalDetector(fn: () => boolean): () => void {
  externalPortalDetectors.add(fn);
  return () => { externalPortalDetectors.delete(fn); };
}

export function isExternalPortalMode(): boolean {
  for (const detect of externalPortalDetectors) if (detect()) return true;
  return false;
}

export function isAnyPortalMode(): boolean {
  return isTesterPortalMode() || isExternalPortalMode();
}
