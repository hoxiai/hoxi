// web/src/components/settings/McpServersSection.tsx
import { createMemo, createSignal, For, onCleanup, onMount, Show } from "solid-js";
import { Cpu, KeyRound, Link2, LoaderCircle, Plus, ShieldCheck, Trash2 } from "lucide-solid";
import { t } from "../../i18n";
import {
  buildRemoteMcpServerEntry,
  deleteMcpServer,
  deleteRemoteMcpToken,
  errorMessageOf,
  fetchGlobalConfig,
  findMcpAuthStatus,
  loadMcpAuthStatus,
  loadRemoteTunnelStatus,
  parseCustomHeadersInput,
  pollRemoteMcpOAuth,
  remoteTunnel,
  resolveOfficialMcpURL,
  saveMcpServer,
  saveRemoteMcpToken,
  startRemoteMcpOAuth,
} from "../../store/workspace";
import { SettingGroup } from "./setting-controls";

type RemoteAuthMode = "none" | "oauth" | "bearer";

const inputClass =
  "rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] px-3 py-1.5 font-mono text-[12px] text-[var(--text-primary)] placeholder:text-[var(--text-faint)] outline-none focus:border-[var(--accent-primary)]";

const VALID_MCP_SERVER_ID_RE = /^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$/;

export function McpServersSection() {
  const [mcpServers, setMcpServers] = createSignal<Record<string, any>>({});
  const [showAddMcp, setShowAddMcp] = createSignal(false);
  const [mcpName, setMcpName] = createSignal("");
  const [mcpType, setMcpType] = createSignal<"local" | "remote">("local");
  const [mcpTarget, setMcpTarget] = createSignal("");
  const [authMode, setAuthMode] = createSignal<RemoteAuthMode>("oauth");
  const [bearerToken, setBearerToken] = createSignal("");
  const [tokenScope, setTokenScope] = createSignal("");
  const [customHeaders, setCustomHeaders] = createSignal("");
  const [saving, setSaving] = createSignal(false);
  const [authorizingId, setAuthorizingId] = createSignal<string | null>(null);
  const [editingTokenId, setEditingTokenId] = createSignal<string | null>(null);
  const [rowTokenInput, setRowTokenInput] = createSignal("");
  const [rowScopeInput, setRowScopeInput] = createSignal("");
  const [feedback, setFeedback] = createSignal<{ ok: boolean; text: string } | null>(null);

  let feedbackTimer: ReturnType<typeof setTimeout> | undefined;
  let pollTimer: ReturnType<typeof setInterval> | undefined;
  let disposed = false;
  let oauthFlowGen = 0;

  const stopOAuthPoll = () => {
    oauthFlowGen++;
    if (pollTimer !== undefined) {
      clearInterval(pollTimer);
      pollTimer = undefined;
    }
    if (!disposed) setAuthorizingId(null);
  };

  const setTimedFeedback = (next: { ok: boolean; text: string }) => {
    if (disposed) return;
    if (feedbackTimer !== undefined) clearTimeout(feedbackTimer);
    setFeedback(next);
    if (next.ok) {
      feedbackTimer = setTimeout(() => {
        feedbackTimer = undefined;
        if (!disposed) setFeedback(null);
      }, 4000);
    }
  };

  onCleanup(() => {
    disposed = true;
    if (feedbackTimer !== undefined) clearTimeout(feedbackTimer);
    stopOAuthPoll();
  });

  onMount(() => {
    void (async () => {
      try {
        const cfg = await fetchGlobalConfig();
        if (cfg?.mcp && typeof cfg.mcp === "object") {
          setMcpServers(cfg.mcp);
        }
      } catch {
        /* ignore */
      }
    })();
    void loadMcpAuthStatus().catch(() => {});
    if (!remoteTunnel.loaded) {
      void loadRemoteTunnelStatus().catch(() => {});
    }
  });

  const pairedGoPanelMcpUrl = createMemo(() => {
    const base = (remoteTunnel.status.controllerUrl ?? "").trim().replace(/\/+$/, "");
    return base ? `${base}/mcp` : "";
  });

  const beginOAuthFlow = async (serverId: string, serverUrl: string) => {
    stopOAuthPoll();
    const flowGen = ++oauthFlowGen;
    setAuthorizingId(serverId);
    setFeedback(null);
    try {
      const started = await startRemoteMcpOAuth({ serverId, serverUrl });
      if (disposed || flowGen !== oauthFlowGen) return;
      setTimedFeedback({
        ok: true,
        text: t("models.mcpOAuthWaiting", { id: serverId }),
      });
      pollTimer = setInterval(() => {
        if (disposed || flowGen !== oauthFlowGen) {
          stopOAuthPoll();
          return;
        }
        void (async () => {
          try {
            const res = await pollRemoteMcpOAuth(started.state);
            if (disposed || flowGen !== oauthFlowGen) return;
            if (res.status === "authorized") {
              stopOAuthPoll();
              setTimedFeedback({
                ok: true,
                text: t("models.mcpOAuthAuthorized", { id: serverId }),
              });
            } else if (res.status === "error" || res.status === "expired") {
              stopOAuthPoll();
              setTimedFeedback({
                ok: false,
                text: res.error || t("models.mcpServerOAuthFailed", { id: serverId }),
              });
            }
          } catch (err: unknown) {
            if (disposed || flowGen !== oauthFlowGen) return;
            stopOAuthPoll();
            setTimedFeedback({ ok: false, text: errorMessageOf(err, t("models.mcpServerOAuthFailed", { id: serverId })) });
          }
        })();
      }, 1500);
    } catch (err: unknown) {
      if (disposed || flowGen !== oauthFlowGen) return;
      stopOAuthPoll();
      setTimedFeedback({
        ok: false,
        text: errorMessageOf(err, t("models.mcpServerOAuthFailed", { id: serverId })),
      });
    }
  };

  const resetForm = () => {
    setMcpName("");
    setMcpTarget("");
    setBearerToken("");
    setTokenScope("");
    setCustomHeaders("");
    setShowAddMcp(false);
  };

  const prefillPairedGoPanel = () => {
    const url = pairedGoPanelMcpUrl();
    if (!url) return;
    setMcpName("gopanel");
    setMcpType("remote");
    setMcpTarget(url);
    setAuthMode("oauth");
    setShowAddMcp(true);
  };

  const onAddMcpServer = async (ev: Event) => {
    ev.preventDefault();
    const id = mcpName().trim().replace(/[^a-zA-Z0-9._-]/g, "-");
    const target = mcpTarget().trim();
    if (!id || !target || saving()) return;
    if (!VALID_MCP_SERVER_ID_RE.test(id)) {
      setTimedFeedback({ ok: false, text: t("models.mcpInvalidServerId") });
      return;
    }
    setSaving(true);
    setFeedback(null);
    try {
      let entry: Record<string, unknown>;
      if (mcpType() === "local") {
        entry = { type: "local", command: target.split(/\s+/), enabled: true };
      } else {
        const headers = parseCustomHeadersInput(customHeaders());
        entry = buildRemoteMcpServerEntry({ url: target, headers });
      }
      const cfg = await saveMcpServer(id, entry);
      setMcpServers(cfg?.mcp && typeof cfg.mcp === "object" ? cfg.mcp : { [id]: entry });

      const mode = mcpType() === "remote" ? authMode() : "none";
      const tokenVal = bearerToken().trim();
      const scopeVal = tokenScope().trim();

      if (mode === "bearer" && tokenVal) {
        await saveRemoteMcpToken({
          serverId: id,
          serverUrl: target,
          accessToken: tokenVal,
          scope: scopeVal || undefined,
        });
        resetForm();
        setTimedFeedback({ ok: true, text: t("models.mcpAddedWithToken", { id }) });
      } else if (mode === "oauth") {
        resetForm();
        await beginOAuthFlow(id, target);
      } else {
        resetForm();
        setTimedFeedback({ ok: true, text: t("models.mcpAdded", { id }) });
      }
    } catch (err: unknown) {
      setTimedFeedback({ ok: false, text: errorMessageOf(err, t("models.mcpAddFailed")) });
    } finally {
      setSaving(false);
    }
  };

  const onRemoveMcpServer = async (id: string) => {
    if (saving()) return;
    setSaving(true);
    try {
      const cfg = await deleteMcpServer(id);
      setMcpServers(cfg?.mcp && typeof cfg.mcp === "object" ? cfg.mcp : {});
      await deleteRemoteMcpToken(id).catch(() => {});
      if (editingTokenId() === id) {
        setEditingTokenId(null);
      }
      setTimedFeedback({ ok: true, text: t("models.mcpRemoved", { id }) });
    } catch (err: unknown) {
      setTimedFeedback({ ok: false, text: errorMessageOf(err, t("models.mcpRemoveFailed")) });
    } finally {
      setSaving(false);
    }
  };

  const openRowTokenEditor = (id: string) => {
    if (editingTokenId() === id) {
      setEditingTokenId(null);
      return;
    }
    setRowTokenInput("");
    setRowScopeInput(findMcpAuthStatus(id)?.scope ?? "");
    setEditingTokenId(id);
  };

  const onSaveRowToken = async (ev: Event, id: string, serverUrl: string) => {
    ev.preventDefault();
    const tok = rowTokenInput().trim();
    if (!tok || saving()) return;
    setSaving(true);
    try {
      await saveRemoteMcpToken({
        serverId: id,
        serverUrl,
        accessToken: tok,
        scope: rowScopeInput().trim() || undefined,
      });
      setRowTokenInput("");
      setEditingTokenId(null);
      setTimedFeedback({ ok: true, text: t("models.mcpTokenUpdated", { id }) });
    } catch (err: unknown) {
      setTimedFeedback({
        ok: false,
        text: errorMessageOf(err, t("models.mcpTokenSaveFailed", { id })),
      });
    } finally {
      setSaving(false);
    }
  };

  const onClearRowToken = async (id: string) => {
    if (saving()) return;
    setSaving(true);
    try {
      await deleteRemoteMcpToken(id);
      setRowTokenInput("");
      setEditingTokenId(null);
      setTimedFeedback({ ok: true, text: t("models.mcpTokenCleared", { id }) });
    } catch (err: unknown) {
      setTimedFeedback({
        ok: false,
        text: errorMessageOf(err, t("models.mcpTokenSaveFailed", { id })),
      });
    } finally {
      setSaving(false);
    }
  };

  return (
    <SettingGroup
      title={t("models.mcpTitle")}
      tip={t("models.mcpSubtitle")}
      action={
        <div class="flex items-center gap-1.5">
          <Show when={pairedGoPanelMcpUrl() && !mcpServers()["gopanel"]}>
            <button
              type="button"
              onClick={prefillPairedGoPanel}
              class="hoxi-press inline-flex items-center gap-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 text-[12px] font-medium text-[var(--accent-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
            >
              <Link2 size={12} />
              <span>{t("models.mcpConnectPairedGoPanelBtn")}</span>
            </button>
          </Show>
          <button
            type="button"
            onClick={() => setShowAddMcp((v) => !v)}
            class="hoxi-press inline-flex items-center gap-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 text-[12px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
          >
            <Show when={!showAddMcp()}>
              <Plus size={12} />
            </Show>
            <span>{showAddMcp() ? t("common.cancel") : t("models.add")}</span>
          </button>
        </div>
      }
    >
      <Show when={showAddMcp()}>
        <form onSubmit={(e) => void onAddMcpServer(e)} class="p-4 space-y-2.5">
          <div class="flex flex-wrap items-center gap-2">
            <input
              type="text"
              placeholder={t("models.mcpServerId")}
              value={mcpName()}
              onInput={(e) => setMcpName(e.currentTarget.value)}
              class={`w-40 ${inputClass}`}
            />
            <select
              value={mcpType()}
              onChange={(e) => setMcpType(e.currentTarget.value as "local" | "remote")}
              class="rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] px-2.5 py-1.5 text-[12px] text-[var(--text-primary)] outline-none"
            >
              <option value="local">{t("models.localCommand")}</option>
              <option value="remote">{t("models.remoteUrl")}</option>
            </select>
            <input
              type="text"
              placeholder={
                mcpType() === "local"
                  ? "npx -y @modelcontextprotocol/server-filesystem ."
                  : resolveOfficialMcpURL()
              }
              value={mcpTarget()}
              onInput={(e) => setMcpTarget(e.currentTarget.value)}
              class={`min-w-[220px] flex-1 ${inputClass}`}
            />
          </div>

          <Show when={mcpType() === "remote"}>
            <div class="space-y-2">
              <div class="flex flex-wrap items-center gap-2">
                <select
                  value={authMode()}
                  onChange={(e) => setAuthMode(e.currentTarget.value as RemoteAuthMode)}
                  class="rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] px-2.5 py-1.5 text-[12px] text-[var(--text-primary)] outline-none"
                >
                  <option value="oauth">{t("models.mcpAuthModeOAuth")}</option>
                  <option value="bearer">{t("models.mcpAuthModeBearer")}</option>
                  <option value="none">{t("models.mcpAuthModeNone")}</option>
                </select>
                <Show when={authMode() === "bearer"}>
                  <input
                    type="password"
                    autocomplete="off"
                    placeholder={t("models.mcpBearerTokenPlaceholder")}
                    value={bearerToken()}
                    onInput={(e) => setBearerToken(e.currentTarget.value)}
                    class={`min-w-[200px] flex-1 ${inputClass}`}
                  />
                  <input
                    type="text"
                    placeholder={t("models.mcpScopePlaceholder")}
                    value={tokenScope()}
                    onInput={(e) => setTokenScope(e.currentTarget.value)}
                    class={`w-48 ${inputClass}`}
                  />
                </Show>
              </div>
              <textarea
                rows={2}
                spellcheck={false}
                placeholder={t("models.mcpCustomHeadersPlaceholder")}
                value={customHeaders()}
                onInput={(e) => setCustomHeaders(e.currentTarget.value)}
                class={`w-full resize-y ${inputClass}`}
              />
            </div>
          </Show>

          <div class="flex items-center justify-end">
            <button
              type="submit"
              disabled={saving() || !mcpName().trim() || !mcpTarget().trim()}
              class="inline-flex items-center gap-1 rounded-xl bg-[var(--accent-primary)] px-3.5 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] disabled:opacity-40 cursor-pointer"
            >
              <Plus size={13} />
              <span>{t("models.add")}</span>
            </button>
          </div>
        </form>
      </Show>

      <Show
        when={Object.keys(mcpServers()).length > 0}
        fallback={
          <Show when={!showAddMcp()}>
            <p class="px-5 py-3.5 text-[12.5px] text-[var(--text-muted)]">
              {t("models.noMcpServers")}
            </p>
          </Show>
        }
      >
        <div class="p-4 space-y-1.5">
          <For each={Object.entries(mcpServers())}>
            {([id, srv]) => {
              const isRemote = () => srv?.type === "remote" || Boolean(srv?.url && !Array.isArray(srv?.command));
              const tokenInfo = () => findMcpAuthStatus(id);
              const remoteUrl = () => (typeof srv?.url === "string" ? srv.url.trim() : "");
              return (
                <div class="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)]/70">
                  <div class="flex items-center justify-between gap-2 px-3.5 py-2">
                    <div class="flex items-center gap-2 min-w-0">
                      <Cpu size={14} class="text-[var(--accent-primary)] shrink-0" />
                      <span class="font-mono text-[12px] font-semibold text-[var(--text-primary)] shrink-0">
                        {id}
                      </span>
                      <Show when={tokenInfo()?.hasToken}>
                        <span
                          title={tokenInfo()?.scope || undefined}
                          class={`inline-flex items-center gap-0.5 rounded-md px-1.5 py-0.5 text-[10px] font-medium shrink-0 ${
                            tokenInfo()?.expired || tokenInfo()?.revoked
                              ? "bg-[var(--danger-surface)] text-[var(--danger-text)]"
                              : "bg-[var(--ok-surface)] text-[var(--ok-text)]"
                          }`}
                        >
                          <KeyRound size={10} />
                          <span>
                            {tokenInfo()?.revoked
                              ? t("models.mcpAuthRevokedBadge")
                              : tokenInfo()?.expired
                                ? t("models.mcpAuthExpiredBadge")
                                : tokenInfo()?.authType === "oauth"
                                  ? "OAuth 2.1"
                                  : "Bearer"}
                          </span>
                        </span>
                      </Show>
                      <span class="truncate font-mono text-[11px] text-[var(--text-muted)]">
                        {Array.isArray(srv?.command)
                          ? srv.command.join(" ")
                          : srv?.url || srv?.type || "mcp"}
                      </span>
                    </div>
                    <div class="flex items-center gap-1.5 shrink-0">
                      <Show when={isRemote() && remoteUrl()}>
                        <button
                          type="button"
                          onClick={() => openRowTokenEditor(id)}
                          class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-1 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
                        >
                          <KeyRound size={12} />
                          <span>{t("models.mcpSetTokenBtn")}</span>
                        </button>
                        <button
                          type="button"
                          disabled={authorizingId() === id}
                          onClick={() => void beginOAuthFlow(id, remoteUrl())}
                          class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-1 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] disabled:opacity-50 cursor-pointer"
                        >
                          <Show when={authorizingId() === id} fallback={<ShieldCheck size={12} />}>
                            <LoaderCircle size={12} class="animate-spin" />
                          </Show>
                          <span>
                            {authorizingId() === id
                              ? t("models.mcpAuthorizingBtn")
                              : t("models.mcpAuthorizeOAuthBtn")}
                          </span>
                        </button>
                      </Show>
                      <button
                        type="button"
                        onClick={() => void onRemoveMcpServer(id)}
                        class="text-[var(--text-muted)] hover:text-[var(--danger-text)] p-1 cursor-pointer"
                        title={t("models.removeMcpTooltip")}
                        aria-label={t("models.removeMcpTooltip")}
                      >
                        <Trash2 size={13} />
                      </button>
                    </div>
                  </div>
                  <Show when={editingTokenId() === id}>
                    <form
                      onSubmit={(ev) => void onSaveRowToken(ev, id, remoteUrl())}
                      class="flex flex-wrap items-center gap-2 border-t border-[var(--border-subtle)] px-3.5 py-2.5"
                    >
                      <input
                        type="password"
                        autocomplete="off"
                        placeholder={t("models.mcpBearerTokenPlaceholder")}
                        value={rowTokenInput()}
                        onInput={(e) => setRowTokenInput(e.currentTarget.value)}
                        class={`min-w-[200px] flex-1 ${inputClass}`}
                      />
                      <input
                        type="text"
                        placeholder={t("models.mcpScopePlaceholder")}
                        value={rowScopeInput()}
                        onInput={(e) => setRowScopeInput(e.currentTarget.value)}
                        class={`w-44 ${inputClass}`}
                      />
                      <button
                        type="submit"
                        disabled={saving() || !rowTokenInput().trim()}
                        class="rounded-lg bg-[var(--accent-primary)] px-2.5 py-1 text-[11px] font-medium text-[var(--accent-foreground)] disabled:opacity-40 cursor-pointer"
                      >
                        {t("common.save")}
                      </button>
                      <Show when={tokenInfo()?.hasToken}>
                        <button
                          type="button"
                          disabled={saving()}
                          onClick={() => void onClearRowToken(id)}
                          class="rounded-lg border border-[var(--border-subtle)] px-2.5 py-1 text-[11px] text-[var(--danger-text)] hover:bg-[var(--danger-surface)] disabled:opacity-40 cursor-pointer"
                        >
                          {t("models.mcpClearTokenBtn")}
                        </button>
                      </Show>
                      <button
                        type="button"
                        onClick={() => setEditingTokenId(null)}
                        class="rounded-lg px-2 py-1 text-[11px] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                      >
                        {t("common.cancel")}
                      </button>
                    </form>
                  </Show>
                </div>
              );
            }}
          </For>
        </div>
      </Show>

      <Show when={feedback()}>
        <div class="px-4 py-2.5">
          <div
            class={`rounded-xl border px-3.5 py-2 text-[12px] ${
              feedback()!.ok
                ? "border-[var(--ok-border)] bg-[var(--ok-surface)] text-[var(--ok-text)]"
                : "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]"
            }`}
          >
            {feedback()!.text}
          </div>
        </div>
      </Show>
    </SettingGroup>
  );
}
