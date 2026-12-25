// Compact task-plan entry anchored to the composer's upper-right edge.
import {
  createEffect,
  createMemo,
  createSignal,
  createUniqueId,
  For,
  Match,
  on,
  onCleanup,
  Show,
  Switch,
} from "solid-js";
import { Check, Circle, CornerDownRight, ListTodo, LoaderCircle, Minus, Pause, Plus, Workflow, X, XCircle } from "lucide-solid";
import { t } from "../../i18n";
import {
  appendTaskToRunningSession,
  canAppendInTurn,
  collectCurrentTaskTurns,
  errorMessageOf,
  isSessionBusy,
  sessionDirectory,
  spawnBackgroundSubtask,
  workspace,
} from "../../store/workspace";
import { createIMECompositionGuard } from "./composer-keyboard";
import {
  findLatestTodoPart,
  normalizeTodoItems,
  type NormalizedTodoItem,
} from "../../store/task-progress";
import { hasActiveSubagentInCycle } from "./task-progress-helpers";

export default function TaskProgressCard() {
  const [preview, setPreview] = createSignal(false);
  const [pinned, setPinned] = createSignal(false);
  const [completionVisible, setCompletionVisible] = createSignal(false);
  const [fading, setFading] = createSignal(false);
  const [newTaskText, setNewTaskText] = createSignal("");
  const [addMode, setAddMode] = createSignal<"in-turn" | "subtask">("in-turn");
  const [addingTask, setAddingTask] = createSignal(false);
  const [addError, setAddError] = createSignal<string | null>(null);
  const imeGuard = createIMECompositionGuard();
  const panelID = createUniqueId();
  let container: HTMLDivElement | undefined;
  let trigger: HTMLButtonElement | undefined;
  let openTimer: ReturnType<typeof setTimeout> | undefined;
  let closeTimer: ReturnType<typeof setTimeout> | undefined;
  let finishTimer: ReturnType<typeof setTimeout> | undefined;
  let fadeTimer: ReturnType<typeof setTimeout> | undefined;

  const sessionID = () => workspace.activeSessionID;
  const cycleTurns = createMemo(() => collectCurrentTaskTurns(sessionID()));
  const cycleID = createMemo(() => `${sessionID() ?? ""}:${cycleTurns()[0]?.info.id ?? ""}`);
  const isAlive = createMemo(() =>
    isSessionBusy(sessionID()) || hasActiveSubagentInCycle(cycleTurns(), sessionID())
  );
  const interrupted = () => {
    const id = sessionID();
    return Boolean(id && workspace.interruptedBySession[id]);
  };
  const todos = createMemo(() => normalizeTodoItems(
    findLatestTodoPart(cycleTurns())?.todos ?? [], isAlive(), interrupted()
  ));
  const completed = createMemo(() => todos().filter((todo) => todo.status === "completed").length);
  const isSettled = createMemo(() => todos().length > 0 && todos().every(
    (todo) => todo.status === "completed" || todo.status === "cancelled"
  ));
  const expanded = () => preview() || pinned();
  const canAddDuringTask = createMemo(() => Boolean(sessionID() && isAlive()));
  const supportsStepAppend = createMemo(() => canAppendInTurn(sessionID()));
  const visible = () => todos().length > 0 && (
    isAlive() || !isSettled() || completionVisible() || expanded()
  );
  const summary = () => t("timeline.tasksProgress", { completed: completed(), total: todos().length });
  const ringLength = 2 * Math.PI * 8;

  const submitNewTask = async () => {
    const sid = sessionID();
    const text = newTaskText().trim();
    if (!sid || !text || addingTask()) return;
    setAddingTask(true);
    setAddError(null);
    const dir = sessionDirectory(sid) || workspace.rootDir;
    try {
      if (addMode() === "subtask") {
        await spawnBackgroundSubtask(text, sid, dir);
      } else {
        await appendTaskToRunningSession(text, sid, { directory: dir });
      }
      setNewTaskText("");
    } catch (err) {
      setAddError(errorMessageOf(err, t("common.error")));
    } finally {
      setAddingTask(false);
    }
  };

  const clearHoverTimers = () => {
    clearTimeout(openTimer);
    clearTimeout(closeTimer);
  };
  const close = () => {
    clearHoverTimers();
    setPreview(false);
    setPinned(false);
  };

  // Hover/pin state belongs to one task cycle, never the next session or prompt.
  createEffect(on(cycleID, () => {
    close();
    setNewTaskText("");
    setAddError(null);
  }));
  createEffect(() => {
    if (todos().length === 0) close();
  });
  createEffect(on(() => [cycleID(), isAlive(), isSettled()] as const, (next, previous) => {
    clearTimeout(finishTimer);
    clearTimeout(fadeTimer);
    setFading(false);
    const justSettled = previous?.[0] === next[0] && (previous[1] || !previous[2]);
    if (!next[1] && next[2] && justSettled) {
      setCompletionVisible(true);
      finishTimer = setTimeout(() => {
        setFading(true);
        fadeTimer = setTimeout(() => setCompletionVisible(false), 200);
      }, 3000);
    } else {
      setCompletionVisible(false);
    }
  }));

  createEffect(() => {
    if (!expanded()) return;
    const onPointerDown = (event: PointerEvent) => {
      if (!container?.contains(event.target as Node)) close();
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      event.preventDefault();
      event.stopPropagation();
      const restoreFocus = container?.contains(document.activeElement);
      close();
      if (restoreFocus) trigger?.focus();
    };
    document.addEventListener("pointerdown", onPointerDown, true);
    document.addEventListener("keydown", onKeyDown, true);
    onCleanup(() => {
      document.removeEventListener("pointerdown", onPointerDown, true);
      document.removeEventListener("keydown", onKeyDown, true);
    });
  });
  onCleanup(() => {
    clearHoverTimers();
    clearTimeout(finishTimer);
    clearTimeout(fadeTimer);
  });

  const statusLabel = (todo: NormalizedTodoItem) => {
    switch (todo.status) {
      case "completed": return t("timeline.taskStatusCompleted");
      case "cancelled": return t("timeline.taskStatusCancelled");
      case "failed": return t("timeline.taskStatusFailed");
      case "interrupted": return t("timeline.taskStatusPaused");
      case "in_progress": return isAlive()
        ? t("timeline.taskStatusRunning") : t("timeline.taskStatusPaused");
      default: return t("timeline.taskStatusPending");
    }
  };

  return (
    <Show when={visible()}>
      <div
        ref={container}
        class={`mb-2 relative z-40 ml-auto shrink-0 transition-opacity duration-200 motion-reduce:transition-none ${
          fading() && !expanded() ? "opacity-0" : "opacity-100"
        }`}
        onPointerEnter={(event) => {
          if (event.pointerType !== "mouse") return;
          clearHoverTimers();
          openTimer = setTimeout(() => setPreview(true), 250);
        }}
        onPointerLeave={() => {
          clearHoverTimers();
          closeTimer = setTimeout(() => setPreview(false), 150);
        }}
      >
        <button
          ref={trigger}
          type="button"
          aria-label={summary()}
          aria-expanded={expanded()}
          aria-controls={expanded() ? panelID : undefined}
          aria-haspopup="dialog"
          class={`flex h-7 w-7 cursor-pointer items-center justify-center rounded-full outline-none transition-colors focus-visible:ring-2 focus-visible:ring-[var(--accent-primary)] ${
            expanded() ? "bg-[var(--bg-hover)] text-[var(--text-primary)]"
              : "text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
          }`}
          onClick={() => {
            const wasPinned = pinned();
            clearHoverTimers();
            setPreview(false);
            setPinned(!wasPinned);
          }}
          onKeyDown={(event) => {
            if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return;
            event.preventDefault();
            setPinned(true);
          }}
        >
          <span class="relative flex h-[18px] w-[18px] items-center justify-center" aria-hidden="true">
            <Show
              when={todos().length > 0}
              fallback={<ListTodo size={13} />}
            >
              <svg viewBox="0 0 20 20" class="absolute inset-0 h-full w-full -rotate-90 fill-none" stroke-width="1.25">
                <circle cx="10" cy="10" r="8" class="stroke-[var(--border-subtle)]" />
                <circle
                  cx="10" cy="10" r="8" stroke="currentColor" stroke-linecap="round"
                  stroke-dasharray={String(ringLength)}
                  stroke-dashoffset={ringLength * (1 - completed() / Math.max(1, todos().length))}
                  class={`transition-[stroke-dashoffset] duration-300 motion-reduce:transition-none ${
                    completed() === todos().length ? "text-[var(--ok-text)]" : "text-[var(--accent-primary)]/70"
                  }`}
                />
              </svg>
              <Show when={completed() === todos().length} fallback={<ListTodo size={9} />}>
                <Check size={10} class="text-[var(--ok-text)]" />
              </Show>
            </Show>
          </span>
        </button>

        <Show when={expanded()}>
          {/* Padding bridges the gap so moving from trigger to panel keeps it open. */}
          <div class="absolute right-0 bottom-full w-[min(340px,calc(100vw-64px))] pb-1.5">
            <div
              id={panelID} role="dialog" aria-label={t("timeline.taskListLabel")}
              class="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)] p-3 shadow-xl"
            >
              <div class="mb-2 flex items-center justify-between gap-3">
                <span class="text-[12px] font-medium text-[var(--text-secondary)]">{summary()}</span>
                <button
                  type="button" aria-label={t("common.close")}
                  class="flex h-5 w-5 cursor-pointer items-center justify-center rounded text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] focus-visible:outline focus-visible:outline-[var(--accent-primary)]"
                  onClick={() => { close(); trigger?.focus(); }}
                >
                  <X size={12} />
                </button>
              </div>
              <Show when={todos().length > 0}>
                <ul class="max-h-[min(280px,50vh)] space-y-2 overflow-y-auto overscroll-contain selectable-text">
                  <For each={todos()}>
                    {(todo) => (
                      <li class="flex items-start gap-2 text-[12px] leading-relaxed">
                        <span class="mt-1 inline-flex shrink-0" role="img" aria-label={statusLabel(todo)} title={statusLabel(todo)}>
                          <Switch fallback={<Circle size={12} class="text-[var(--text-faint)]" stroke-width={1.5} />}>
                            <Match when={todo.status === "completed"}>
                              <Check size={12} class="text-[var(--text-muted)]" />
                            </Match>
                            <Match when={todo.status === "cancelled"}>
                              <Minus size={12} class="text-[var(--text-faint)]" />
                            </Match>
                            <Match when={todo.status === "failed"}>
                              <XCircle size={12} class="text-[var(--danger-text)]" />
                            </Match>
                            <Match when={todo.status === "interrupted" || (todo.status === "in_progress" && !isAlive())}>
                              <Pause size={12} class="text-[var(--text-muted)]" />
                            </Match>
                            <Match when={todo.status === "in_progress"}>
                              <Circle size={12} class="text-[var(--accent-primary)]" stroke-width={3} />
                            </Match>
                          </Switch>
                        </span>
                        <span class={`min-w-0 break-words ${
                          todo.status === "failed" ? "text-[var(--danger-text)]"
                            : todo.status === "completed" || todo.status === "cancelled" ? "text-[var(--text-muted)]"
                              : todo.status === "in_progress" && isAlive() ? "font-medium text-[var(--text-primary)]"
                                : "text-[var(--text-secondary)]"
                        }`}>{todo.content}</span>
                      </li>
                    )}
                  </For>
                </ul>
              </Show>

              <Show when={canAddDuringTask()}>
                <div class={`${todos().length > 0 ? "mt-2.5 border-t border-[var(--border-subtle)] pt-2.5" : ""} space-y-1.5`}>
                  <div class="flex items-center gap-1">
                    <button
                      type="button"
                      onClick={() => { setPinned(true); setAddMode("in-turn"); }}
                      class={`inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[10.5px] font-medium transition-colors cursor-pointer ${
                        addMode() === "in-turn"
                          ? "bg-[var(--accent-surface)] text-[var(--accent-primary)] border border-[var(--accent-border)]"
                          : "text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] border border-transparent"
                      }`}
                    >
                      <CornerDownRight size={10.5} />
                      <span>{supportsStepAppend() ? t("timeline.taskAddInTurnMode") : t("timeline.taskAddQueueMode")}</span>
                    </button>
                    <button
                      type="button"
                      onClick={() => { setPinned(true); setAddMode("subtask"); }}
                      class={`inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[10.5px] font-medium transition-colors cursor-pointer ${
                        addMode() === "subtask"
                          ? "bg-[var(--accent-surface)] text-[var(--accent-primary)] border border-[var(--accent-border)]"
                          : "text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] border border-transparent"
                      }`}
                    >
                      <Workflow size={10.5} />
                      <span>{t("timeline.taskAddSubtaskMode")}</span>
                    </button>
                  </div>
                  <div class="flex items-center gap-1.5">
                    <input
                      type="text"
                      value={newTaskText()}
                      disabled={addingTask()}
                      placeholder={t("timeline.taskAddPlaceholder")}
                      onFocus={() => setPinned(true)}
                      onInput={(ev) => {
                        setPinned(true);
                        setNewTaskText(ev.currentTarget.value);
                        if (addError()) setAddError(null);
                      }}
                      onCompositionStart={() => imeGuard.onCompositionStart()}
                      onCompositionEnd={() => imeGuard.onCompositionEnd()}
                      onBlur={() => imeGuard.reset()}
                      onKeyDown={(ev) => {
                        if (imeGuard.isIMEKeyEvent(ev)) return;
                        if (ev.key === "Enter" && !ev.shiftKey) {
                          ev.preventDefault();
                          ev.stopPropagation();
                          void submitNewTask();
                        }
                      }}
                      class="min-w-0 flex-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-1 text-[11.5px] text-[var(--text-primary)] placeholder:text-[var(--text-faint)] outline-none focus:border-[var(--accent-border)]"
                    />
                    <button
                      type="button"
                      disabled={addingTask() || !newTaskText().trim()}
                      onClick={() => void submitNewTask()}
                      aria-label={t("timeline.taskAddSubmit")}
                      class="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-lg bg-[var(--accent-primary)] text-[var(--accent-foreground)] hover:opacity-90 disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer"
                    >
                      <Show when={!addingTask()} fallback={<LoaderCircle size={11} class="animate-spin" />}>
                        <Plus size={12} />
                      </Show>
                    </button>
                  </div>
                  <Show when={addError()}>
                    {(msg) => <p class="text-[10.5px] text-[var(--danger-text)] break-words">{msg()}</p>}
                  </Show>
                </div>
              </Show>
            </div>
          </div>
        </Show>
      </div>
    </Show>
  );
}
