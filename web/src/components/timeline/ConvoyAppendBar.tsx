// web/src/components/timeline/ConvoyAppendBar.tsx
// Compact inline form to append a new subtask (parallel or dependent) to an
// active Convoy plan without interrupting in-flight tasks or the parent turn.
import { createMemo, createSignal, For, Show } from "solid-js";
import { LoaderCircle, Plus } from "lucide-solid";
import { t } from "../../i18n";
import {
  appendConvoyPlanTasks,
  errorMessageOf,
  formatConvoyTaskTitle,
  isConvoyPlanAppendable,
  type ConvoyPlan,
} from "../../store/workspace";
import { createIMECompositionGuard } from "./composer-keyboard";

export function ConvoyAppendBar(props: {
  plan: ConvoyPlan;
  compact?: boolean;
  onAppended?: (plan: ConvoyPlan) => void;
}) {
  const [prompt, setPrompt] = createSignal("");
  const [dependsOn, setDependsOn] = createSignal("");
  const [submitting, setSubmitting] = createSignal(false);
  const [error, setError] = createSignal<string | null>(null);
  const imeGuard = createIMECompositionGuard();

  const appendable = createMemo(() => isConvoyPlanAppendable(props.plan));
  const dependencyChoices = createMemo(() =>
    (props.plan.tasks ?? []).filter(
      (task) => task.status !== "failed" && task.status !== "blocked" && task.status !== "cancelled"
    )
  );

  const onSubmit = async () => {
    const clean = prompt().trim();
    if (!clean || submitting() || !appendable()) return;
    const planID = props.plan.id;
    const dep = dependsOn().trim();
    const title = formatConvoyTaskTitle({ id: "subtask", prompt: clean }, 64) || "Subtask";
    setSubmitting(true);
    setError(null);
    try {
      const updated = await appendConvoyPlanTasks(planID, {
        concurrency: Math.max(props.plan.concurrency || 1, 3),
        tasks: [
          {
            title,
            prompt: clean,
            ...(dep ? { dependsOn: [dep] } : {}),
          },
        ],
      });
      setPrompt("");
      setDependsOn("");
      props.onAppended?.(updated);
    } catch (err) {
      setError(errorMessageOf(err, t("common.error")));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Show when={appendable()}>
      <div
        class={`border-t border-[var(--border-subtle)]/70 ${
          props.compact ? "bg-[var(--bg-inset)]/40 px-2 py-1.5" : "bg-[var(--bg-inset)]/35 px-3 py-2"
        } space-y-1.5`}
      >
        <div class="flex items-center gap-1.5">
          <input
            type="text"
            value={prompt()}
            disabled={submitting()}
            placeholder={t("timeline.convoyAppendPlaceholder")}
            onInput={(ev) => {
              setPrompt(ev.currentTarget.value);
              if (error()) setError(null);
            }}
            onCompositionStart={() => imeGuard.onCompositionStart()}
            onCompositionEnd={() => imeGuard.onCompositionEnd()}
            onBlur={() => imeGuard.reset()}
            onKeyDown={(ev) => {
              if (imeGuard.isIMEKeyEvent(ev)) return;
              if (ev.key === "Enter" && !ev.shiftKey) {
                ev.preventDefault();
                ev.stopPropagation();
                void onSubmit();
              }
            }}
            class="min-w-0 flex-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-1 text-[11.5px] text-[var(--text-primary)] placeholder:text-[var(--text-faint)] outline-none focus:border-[var(--accent-border)]"
          />
          <Show when={dependencyChoices().length > 0}>
            <select
              value={dependsOn()}
              disabled={submitting()}
              onChange={(ev) => setDependsOn(ev.currentTarget.value)}
              class="max-w-[112px] shrink-0 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-1.5 py-1 text-[11px] text-[var(--text-secondary)] outline-none focus:border-[var(--accent-border)] cursor-pointer"
            >
              <option value="">{t("timeline.convoyAppendDependsNone")}</option>
              <For each={dependencyChoices()}>
                {(task) => (
                  <option value={task.id}>
                    {t("timeline.convoyAppendDependsOn", { id: task.id })}
                  </option>
                )}
              </For>
            </select>
          </Show>
          <button
            type="button"
            disabled={submitting() || !prompt().trim()}
            onClick={() => void onSubmit()}
            class="inline-flex shrink-0 items-center gap-1 rounded-lg bg-[var(--accent-primary)] px-2 py-1 text-[11px] font-medium text-[var(--accent-foreground)] hover:opacity-90 disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer"
          >
            <Show when={!submitting()} fallback={<LoaderCircle size={11} class="animate-spin" />}>
              <Plus size={11} />
            </Show>
            <span>{t("timeline.convoyAppendBtn")}</span>
          </button>
        </div>
        <Show when={error()}>
          {(msg) => <p class="text-[10.5px] text-[var(--danger-text)] break-words">{msg()}</p>}
        </Show>
      </div>
    </Show>
  );
}
