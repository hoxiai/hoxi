export function isDirectoryInScopes(dir: string | undefined, scopes: Set<string>): boolean {
  if (!dir) return false;
  if (scopes.has(dir)) return true;
  const wtIdx = dir.indexOf("/.hoxi/worktrees/");
  if (wtIdx > 0 && scopes.has(dir.slice(0, wtIdx))) return true;
  for (const scope of scopes) {
    if (scope && dir.startsWith(scope + "/")) return true;
  }
  return false;
}

// Each directory request owns its original set of pending IDs. A caller
// joining an older poll must not widen that set to include later SSE events.
export function createApprovalPoll<T extends { id: string }>(
  pending: () => T[],
  directoryFor: (item: T) => string | undefined,
  list: (scope: string) => Promise<T[]>
) {
  type Snapshot = { known: Set<string>; rows: T[] };
  const inFlight = new Map<string, Promise<Snapshot>>();

  async function fetchScope(scope: string): Promise<Snapshot> {
    const existing = inFlight.get(scope);
    if (existing) return existing;
    const requestedScope = new Set([scope]);
    const known = new Set(pending()
      .filter((item) => isDirectoryInScopes(directoryFor(item), requestedScope))
      .map((item) => item.id));
    const request = list(scope).then((rows) => ({ known, rows })).finally(() => {
      inFlight.delete(scope);
    });
    inFlight.set(scope, request);
    return request;
  }

  return async (scopes: string[]) => {
    const results = await Promise.allSettled(scopes.map(fetchScope));
    const checked = new Set<string>();
    const items = new Map<string, T>();
    let responded = false;
    for (const result of results) {
      if (result.status !== "fulfilled" || !Array.isArray(result.value.rows)) continue;
      responded = true;
      for (const id of result.value.known) checked.add(id);
      for (const row of result.value.rows) if (row?.id) items.set(row.id, row);
    }
    return responded ? { checked, items } : null;
  };
}
