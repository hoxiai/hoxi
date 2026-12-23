// web/src/components/timeline/SideChatModelPicker.tsx
// Compact searchable model picker (HTTP + local CLI) for the Side Chat composer toolbar.
import { createEffect, createMemo, createSignal, For, on, onCleanup, onMount, Show } from "solid-js";
import { Portal } from "solid-js/web";
import {
  AlertTriangle,
  Check,
  ChevronDown,
  Clock,
  Cpu,
  Link2,
  Plus,
  Search,
  Star,
  X,
} from "lucide-solid";
import { t } from "../../i18n";
import {
  formatSideChatModelDisplay,
  getSideChatProviderModelGroups,
  isCustomOrConfiguredProvider,
  openProviderModal,
  rankModelSearch,
  resolveFavoriteModelEntries,
  resolveRecentModelEntries,
  resolveSideChatModelState,
  setSideChatModel,
  sideChatModelChoiceKey,
} from "../../store/workspace";
import { ProviderIcon } from "../icons";
import { Presence } from "../motion/Presence";
import { getMultiplierBadgeClass } from "../models/model-selector-utils";
import { createIMECompositionGuard } from "./composer-keyboard";

interface PickerModel {
  providerID: string;
  providerName: string;
  modelID: string;
  modelName: string;
  fullKey: string;
  free: boolean;
  multiplier?: string;
  connected?: boolean;
  isCustom?: boolean;
}

type PickerRow =
  | { kind: "section"; key: string; title: string; icon?: "clock" | "star"; count?: number }
  | {
      kind: "option";
      key: string;
      value: string;
      label: string;
      hint?: string;
      hintWarn?: boolean;
      providerID?: string;
      isFollow?: boolean;
      free?: boolean;
      multiplier?: string;
    };

interface PopoverBox {
  left: number;
  top?: number;
  bottom?: number;
  width: number;
  maxHeight: number;
}

function modelOptionRow(prefix: string, model: PickerModel, showProviderHint = true): PickerRow {
  return {
    kind: "option",
    key: `${prefix}:${model.fullKey}`,
    value: model.fullKey,
    label: model.modelName,
    hint: showProviderHint ? model.providerName : undefined,
    providerID: model.providerID,
    free: model.free,
    multiplier: model.multiplier,
  };
}

export default function SideChatModelPicker(props: {
  sessionID: string | null;
  openRequest?: number;
  disabled?: boolean;
  onPicked?: () => void;
}) {
  const [open, setOpen] = createSignal(false);
  const [query, setQuery] = createSignal("");
  const [activeIndex, setActiveIndex] = createSignal(0);
  const [popoverBox, setPopoverBox] = createSignal<PopoverBox>({
    left: 16,
    bottom: 64,
    width: 340,
    maxHeight: 360,
  });
  let triggerRef: HTMLButtonElement | undefined;
  let popoverRef: HTMLDivElement | undefined;
  let searchRef: HTMLInputElement | undefined;
  let focusTimer: ReturnType<typeof setTimeout> | undefined;
  const imeGuard = createIMECompositionGuard();

  const groups = createMemo(() => getSideChatProviderModelGroups());
  const modelState = createMemo(() => resolveSideChatModelState(props.sessionID));
  const choiceValue = createMemo(() => sideChatModelChoiceKey());

  const allModels = createMemo<PickerModel[]>(() =>
    groups().flatMap((group) => {
      const custom = isCustomOrConfiguredProvider(group.providerID);
      return group.models.map((model) => ({
        providerID: group.providerID,
        providerName: group.providerName,
        modelID: model.id,
        modelName: model.name,
        fullKey: model.fullKey,
        free: model.free,
        multiplier: model.multiplier,
        connected: true,
        isCustom: custom,
      }));
    })
  );

  const activeDisplay = createMemo(() => {
    const state = modelState();
    if (!state.model) return null;
    const found = allModels().find(
      (m) => m.providerID === state.model!.providerID && m.modelID === state.model!.modelID
    );
    if (found) {
      return {
        providerID: found.providerID,
        providerName: found.providerName,
        modelName: found.modelName,
        fullKey: found.fullKey,
        free: found.free,
      };
    }
    const fmt = formatSideChatModelDisplay(state.model.providerID, state.model.modelID);
    return {
      providerID: state.model.providerID,
      providerName: fmt.providerName,
      modelName: fmt.modelName,
      fullKey: fmt.fullKey,
      free: false,
    };
  });

  const followSessionHint = createMemo(() => {
    const state = modelState();
    const sm = state.sessionModel;
    if (!sm) {
      return { text: t("timeline.sideChatModelFollowNone"), warn: false };
    }
    const fmt = formatSideChatModelDisplay(sm.providerID, sm.modelID);
    if (!state.sessionModelSupported) {
      const text =
        state.sessionModelIssue === "no-providers"
          ? t("timeline.sideChatModelNoProvidersNotice")
          : t("timeline.sideChatModelDisconnectedNotice");
      return { text, warn: true };
    }
    return {
      text: t("timeline.sideChatModelFollowHint", {
        model: `${fmt.providerName} · ${fmt.modelName}`,
      }),
      warn: false,
    };
  });

  const recentModels = createMemo<PickerModel[]>(() => resolveRecentModelEntries(allModels(), 4));

  const favoriteModels = createMemo<PickerModel[]>(() =>
    resolveFavoriteModelEntries(allModels(), { limit: 6 })
  );

  const rows = createMemo<PickerRow[]>(() => {
    const out: PickerRow[] = [];
    const q = query().trim();
    if (q) {
      for (const model of rankModelSearch(allModels(), q)) {
        out.push(modelOptionRow("search", model));
      }
      return out;
    }

    const follow = followSessionHint();
    out.push({
      kind: "option",
      key: "special:follow-session",
      value: "",
      label: t("timeline.sideChatModelFollowSession"),
      hint: follow.text,
      hintWarn: follow.warn,
      isFollow: true,
    });

    const recents = recentModels();
    if (recents.length > 0) {
      out.push({
        kind: "section",
        key: "section:recent",
        title: t("models.lastSelectedTitle"),
        icon: "clock",
      });
      for (const model of recents) out.push(modelOptionRow("recent", model));
    }

    const favorites = favoriteModels();
    if (favorites.length > 0) {
      out.push({
        kind: "section",
        key: "section:favorites",
        title: t("models.favorites"),
        icon: "star",
      });
      for (const model of favorites) out.push(modelOptionRow("favorite", model));
    }

    for (const group of groups()) {
      if (group.models.length === 0) continue;
      out.push({
        kind: "section",
        key: `section:provider:${group.providerID}`,
        title: group.providerName,
        count: group.models.length,
      });
      for (const model of group.models) {
        out.push(
          modelOptionRow(
            `provider:${group.providerID}`,
            {
              providerID: group.providerID,
              providerName: group.providerName,
              modelID: model.id,
              modelName: model.name,
              fullKey: model.fullKey,
              free: model.free,
              multiplier: model.multiplier,
            },
            false
          )
        );
      }
    }
    return out;
  });

  const optionRows = createMemo<Array<Extract<PickerRow, { kind: "option" }>>>(() =>
    rows().filter((row): row is Extract<PickerRow, { kind: "option" }> => row.kind === "option")
  );

  const optionIndexOf = createMemo(() => {
    const map = new Map<string, number>();
    optionRows().forEach((row, index) => map.set(row.key, index));
    return map;
  });

  const updatePopoverPosition = () => {
    if (!triggerRef || typeof window === "undefined") return;
    const rect = triggerRef.getBoundingClientRect();
    const cardRect = triggerRef.closest(".chat-composer-glass")?.getBoundingClientRect();
    const gap = 8;
    const margin = 12;
    const idealWidth = cardRect ? Math.round(cardRect.width) : 360;
    const width = Math.max(240, Math.min(idealWidth, 408, window.innerWidth - margin * 2));
    const anchorLeft = cardRect ? cardRect.left : rect.left;
    const spaceAbove = rect.top - gap - margin;
    const spaceBelow = window.innerHeight - rect.bottom - gap - margin;
    const placeAbove = spaceAbove >= 220 || spaceAbove >= spaceBelow;
    const maxHeight = Math.max(180, Math.min(370, placeAbove ? spaceAbove : spaceBelow));
    const left = Math.max(margin, Math.min(anchorLeft, window.innerWidth - width - margin));
    setPopoverBox(
      placeAbove
        ? { left, bottom: window.innerHeight - rect.top + gap, width, maxHeight }
        : { left, top: rect.bottom + gap, width, maxHeight }
    );
  };

  const clearFocusTimer = () => {
    if (focusTimer !== undefined) {
      clearTimeout(focusTimer);
      focusTimer = undefined;
    }
  };

  const close = () => {
    clearFocusTimer();
    imeGuard.reset();
    setOpen(false);
  };

  const openPicker = () => {
    if (props.disabled) return;
    updatePopoverPosition();
    setQuery("");
    const current = choiceValue();
    const idx = optionRows().findIndex((row) => row.value === current);
    setActiveIndex(idx >= 0 ? idx : 0);
    setOpen(true);
    clearFocusTimer();
    focusTimer = setTimeout(() => {
      focusTimer = undefined;
      searchRef?.focus();
    }, 20);
  };

  const toggle = () => {
    if (open()) close();
    else openPicker();
  };

  const choose = (value: string) => {
    close();
    setSideChatModel(value || null);
    props.onPicked?.();
  };

  const scrollOptionIntoView = (index: number) => {
    requestAnimationFrame(() => {
      popoverRef
        ?.querySelector<HTMLElement>(`[data-side-model-index="${index}"]`)
        ?.scrollIntoView({ block: "nearest" });
    });
  };

  const moveActive = (delta: number) => {
    const options = optionRows();
    if (options.length === 0) return;
    const next = (activeIndex() + delta + options.length) % options.length;
    setActiveIndex(next);
    scrollOptionIntoView(next);
  };

  const handleKeyDown = (e: KeyboardEvent) => {
    if (imeGuard.isIMEKeyEvent(e)) return;
    if (e.key === "ArrowDown") {
      e.preventDefault();
      moveActive(1);
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      moveActive(-1);
    } else if (e.key === "Enter") {
      const target = e.target instanceof Element ? e.target : null;
      if (target !== searchRef && !target?.closest('[role="option"]')) return;
      const row = optionRows()[activeIndex()];
      if (row) {
        e.preventDefault();
        choose(row.value);
      }
    } else if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      close();
      triggerRef?.focus();
    }
  };

  createEffect(
    on(
      () => props.openRequest,
      (req) => {
        if (req && !open()) openPicker();
      },
      { defer: true }
    )
  );

  createEffect(() => {
    if (!open()) return;
    updatePopoverPosition();
    const raf = requestAnimationFrame(updatePopoverPosition);
    const onWinKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape" && !imeGuard.isIMEKeyEvent(ev)) {
        ev.preventDefault();
        ev.stopPropagation();
        close();
        triggerRef?.focus();
      }
    };
    window.addEventListener("keydown", onWinKeyDown, true);
    window.addEventListener("resize", updatePopoverPosition);
    window.addEventListener("scroll", updatePopoverPosition, true);
    onCleanup(() => {
      cancelAnimationFrame(raf);
      window.removeEventListener("keydown", onWinKeyDown, true);
      window.removeEventListener("resize", updatePopoverPosition);
      window.removeEventListener("scroll", updatePopoverPosition, true);
    });
  });

  onMount(() => {
    const onDocMouseDown = (e: MouseEvent) => {
      if (!open()) return;
      const target = e.target as Node;
      const path = typeof e.composedPath === "function" ? e.composedPath() : [];
      const inTrigger = triggerRef
        ? path.includes(triggerRef) || triggerRef.contains(target)
        : false;
      const inPopover = popoverRef
        ? path.includes(popoverRef) || popoverRef.contains(target)
        : false;
      if (!inTrigger && !inPopover) close();
    };
    document.addEventListener("mousedown", onDocMouseDown);
    onCleanup(() => document.removeEventListener("mousedown", onDocMouseDown));
  });

  onCleanup(clearFocusTimer);

  const triggerTooltip = createMemo(() => {
    const state = modelState();
    const disp = activeDisplay();
    if (!state.supported) return t("timeline.sideChatModelSelect");
    if (!disp) return t("timeline.sideChatModelSelect");
    return state.mode === "follow-session"
      ? `${t("timeline.sideChatModelFollowSession")} · ${disp.fullKey}`
      : `${disp.providerName} · ${disp.fullKey}`;
  });

  return (
    <div class="relative min-w-0 max-w-[270px]">
      <button
        ref={triggerRef}
        type="button"
        disabled={props.disabled}
        onClick={toggle}
        onKeyDown={(e) => {
          if (e.key === "ArrowDown" && !open()) {
            e.preventDefault();
            openPicker();
          } else if (e.key === "Escape" && open()) {
            e.preventDefault();
            e.stopPropagation();
            close();
          }
        }}
        data-side-chat-model-trigger="true"
        aria-haspopup="listbox"
        aria-expanded={open()}
        title={triggerTooltip()}
        class={`hoxi-press inline-flex max-w-full min-w-0 items-center gap-1.5 overflow-hidden whitespace-nowrap rounded-lg px-2 py-1 text-[11.5px] font-medium outline-none disabled:opacity-50 cursor-pointer ${
          !modelState().supported
            ? "ring-1 ring-inset ring-[var(--warn-border)] bg-[var(--warn-surface)] text-[var(--warn-text)] hover:brightness-105"
            : open()
              ? "bg-[var(--bg-hover)] text-[var(--text-primary)]"
              : "text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
        }`}
      >
        <Show
          when={modelState().supported && activeDisplay()}
          fallback={
            <>
              <AlertTriangle size={12} class="shrink-0" />
              <span class="truncate">{t("timeline.sideChatModelSelect")}</span>
            </>
          }
        >
          {(disp) => (
            <>
              <Show
                when={disp().providerID}
                fallback={<Cpu size={12} class="shrink-0 opacity-75" />}
              >
                {(pid) => <ProviderIcon id={pid()} class="h-3.5 w-3.5 shrink-0" />}
              </Show>
              <span class="min-w-0 truncate">{disp().modelName}</span>
              <Show when={modelState().mode === "follow-session"}>
                <span class="shrink-0 rounded bg-[var(--bg-inset)] px-1 py-px text-[10px] font-normal text-[var(--text-muted)]">
                  {t("timeline.sideChatModelFollowSessionShort")}
                </span>
              </Show>
              <Show when={disp().free}>
                <span class="shrink-0 rounded bg-[var(--ok-surface)] px-1 py-px text-[10px] font-semibold text-[var(--ok-text)]">
                  {t("models.freeModel")}
                </span>
              </Show>
            </>
          )}
        </Show>
        <ChevronDown
          size={12}
          class={`shrink-0 opacity-60 transition-transform duration-150 ${open() ? "rotate-180" : ""}`}
        />
      </button>

      <Presence when={open()}>
        {(state) => (
          <Portal>
            <div
              ref={popoverRef}
              role="listbox"
              data-side-chat-model-picker="true"
              data-state={state()}
              onKeyDown={handleKeyDown}
              style={{
                left: `${popoverBox().left}px`,
                top: popoverBox().top !== undefined ? `${popoverBox().top}px` : undefined,
                bottom:
                  popoverBox().bottom !== undefined ? `${popoverBox().bottom}px` : undefined,
                width: `${popoverBox().width}px`,
                "max-height": `${popoverBox().maxHeight}px`,
                "--hoxi-origin": popoverBox().bottom !== undefined ? "bottom left" : "top left",
              }}
              class="hoxi-popover fixed z-[95] flex flex-col overflow-hidden rounded-2xl border border-[var(--border-strong)] bg-[var(--bg-panel)]"
            >
              <div class="flex shrink-0 items-center gap-2 border-b border-[var(--border-subtle)] px-3 py-2">
                <Search size={13} class="shrink-0 text-[var(--text-faint)]" />
                <input
                  ref={searchRef}
                  type="text"
                  value={query()}
                  placeholder={t("models.searchModels")}
                  onCompositionStart={() => imeGuard.onCompositionStart()}
                  onCompositionEnd={(e) => {
                    imeGuard.onCompositionEnd();
                    setQuery(e.currentTarget.value);
                    setActiveIndex(0);
                  }}
                  onBlur={() => imeGuard.reset()}
                  onInput={(e) => {
                    setQuery(e.currentTarget.value);
                    setActiveIndex(0);
                  }}
                  class="w-full bg-transparent text-[12.5px] text-[var(--text-primary)] placeholder:text-[var(--text-faint)] outline-none selectable-text"
                />
                <Show when={query()}>
                  <button
                    type="button"
                    onClick={() => {
                      setQuery("");
                      setActiveIndex(0);
                      searchRef?.focus();
                    }}
                    class="shrink-0 rounded p-0.5 text-[var(--text-faint)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                    aria-label={t("models.clearSearch")}
                  >
                    <X size={12} />
                  </button>
                </Show>
              </div>

              <div class="inspector-scroll min-h-0 flex-1 overflow-y-auto p-1.5">
                <Show
                  when={optionRows().length > 0 && (allModels().length > 0 || !query().trim())}
                  fallback={
                    <div class="flex flex-col items-center justify-center gap-2 px-4 py-6 text-center text-[12px] text-[var(--text-muted)]">
                      <span>
                        {query().trim()
                          ? t("models.noModelsFound")
                          : t("timeline.sideChatModelEmptyProviders")}
                      </span>
                    </div>
                  }
                >
                  <For each={rows()}>
                    {(row) =>
                      row.kind === "section" ? (
                        <div class="flex items-center justify-between gap-2 px-2 pb-0.5 pt-2 text-[10.5px] font-semibold uppercase tracking-wide text-[var(--text-faint)]">
                          <span class="flex min-w-0 items-center gap-1.5">
                            <Show when={row.icon === "clock"}>
                              <Clock size={10} class="shrink-0" />
                            </Show>
                            <Show when={row.icon === "star"}>
                              <Star size={10} class="shrink-0 text-amber-500" />
                            </Show>
                            <span class="truncate">{row.title}</span>
                          </span>
                          <Show when={row.count !== undefined}>
                            <span class="shrink-0 font-mono text-[10px] opacity-70">{row.count}</span>
                          </Show>
                        </div>
                      ) : (
                        <button
                          type="button"
                          role="option"
                          aria-selected={row.value === choiceValue()}
                          data-side-model-index={optionIndexOf().get(row.key)}
                          onMouseEnter={() => {
                            const index = optionIndexOf().get(row.key);
                            if (index !== undefined) setActiveIndex(index);
                          }}
                          onClick={() => choose(row.value)}
                          class={`flex w-full items-center justify-between gap-2 rounded-xl px-2.5 py-1.5 text-left transition-colors cursor-pointer ${
                            row.value === choiceValue()
                              ? "bg-[var(--accent-surface)] text-[var(--accent-primary)]"
                              : activeIndex() === optionIndexOf().get(row.key)
                                ? "bg-[var(--bg-hover)] text-[var(--text-primary)]"
                                : "text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                          }`}
                        >
                          <span class="flex min-w-0 items-center gap-2">
                            <Show
                              when={row.providerID}
                              fallback={
                                <span class="flex h-4 w-4 shrink-0 items-center justify-center rounded-md bg-[var(--bg-inset)] text-[var(--text-muted)]">
                                  <Link2 size={11} />
                                </span>
                              }
                            >
                              {(providerID) => (
                                <ProviderIcon id={providerID()} class="h-3.5 w-3.5 shrink-0" />
                              )}
                            </Show>
                            <span class="min-w-0">
                              <span class="flex items-center gap-1.5">
                                <span class="truncate text-[12px] font-medium">{row.label}</span>
                                <Show when={row.free}>
                                  <span class="shrink-0 rounded bg-[var(--ok-surface)] px-1.5 py-[1px] text-[10.5px] font-semibold text-[var(--ok-text)]">
                                    {t("models.freeModel")}
                                  </span>
                                </Show>
                                <Show when={row.multiplier}>
                                  <span
                                    class={`shrink-0 rounded px-1.5 py-[1px] font-mono text-[10.5px] font-semibold ${getMultiplierBadgeClass(
                                      row.multiplier,
                                      row.free
                                    )}`}
                                  >
                                    {row.multiplier}
                                  </span>
                                </Show>
                              </span>
                              <Show when={row.hint}>
                                <span
                                  class={`block truncate text-[10.5px] ${
                                    row.hintWarn ? "text-[var(--warn-text)]" : "text-[var(--text-muted)]"
                                  }`}
                                >
                                  {row.hint}
                                </span>
                              </Show>
                            </span>
                          </span>
                          <Show when={row.value === choiceValue()}>
                            <Check size={13} class="shrink-0" />
                          </Show>
                        </button>
                      )
                    }
                  </For>
                  <Show when={!query().trim() && allModels().length === 0}>
                    <div class="mt-2 rounded-xl border border-dashed border-[var(--border-subtle)] bg-[var(--bg-inset)] px-3 py-3 text-center text-[11.5px] text-[var(--text-muted)]">
                      {t("timeline.sideChatModelEmptyProviders")}
                    </div>
                  </Show>
                </Show>
              </div>

              <div class="shrink-0 border-t border-[var(--border-subtle)] bg-[var(--bg-elevated)]/60 p-1.5">
                <button
                  type="button"
                  onClick={() => {
                    close();
                    openProviderModal();
                  }}
                  class="flex w-full items-center justify-center gap-1.5 rounded-lg px-2.5 py-1.5 text-[11.5px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                >
                  <Plus size={12} />
                  <span>{t("timeline.sideChatModelManageProviders")}</span>
                </button>
              </div>
            </div>
          </Portal>
        )}
      </Presence>
    </div>
  );
}
