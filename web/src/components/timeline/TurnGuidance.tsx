import { batch, createMemo, For, Show } from "solid-js";
import { ArrowRight, ChevronDown, ListChecks, X } from "lucide-solid";
import { t } from "../../i18n";
import type { MessageInfo, SnapshotFileDiff } from "../../services/sse-types";
import {
  clearDiffReviewOpenRequest, collectCurrentTaskTurns, diffReviewState, setTurnGuideState, turnGuideState,
  getInternalLLMProviderModelGroups, nextTurnGuide, openDiffInInspector, requestOpenDiffReview,
  requestSessionCommitDraft, type TurnGuide,
} from "../../store/workspace";
import { hasActiveSubagentInCycle } from "./task-progress-helpers";

function guideLabel(guide: TurnGuide): string {
  switch (guide.kind) {
    case "checklist": return t("tasks.guideChecklist", { count: guide.items.length });
    case "shared": return t("tasks.guideShared", { count: guide.count });
    case "scope": return t("tasks.guideScope", { count: guide.count });
    case "findings": return t("tasks.guideFindings", { count: guide.count });
    case "partialReview": return t("tasks.guidePartialReview", { count: guide.count });
    case "staleReview": return t("tasks.guideStaleReview");
    case "failed": return t("tasks.guideFailed");
    case "staleTests": return t("tasks.guideStaleTests");
    case "tests": return t("tasks.guideTests");
    case "testProgress": return t("tasks.guideTestProgress");
    case "checkReview": return t("tasks.guideCheckReview");
    case "prepare": return t("tasks.guidePrepare");
  }
}

function actionFor(guide: TurnGuide) {
  switch (guide.kind) {
    case "checklist": return null;
    case "scope": case "shared": return { label: t("tasks.guideScopeAction"), target: "files" } as const;
    case "failed": case "staleTests": case "tests": case "testProgress": return { label: t("tasks.guideOpenTests"), target: "files" } as const;
    case "findings": case "partialReview": case "staleReview": case "checkReview": return { label: t("tasks.guideOpenReview"), target: "review" } as const;
    case "prepare": return { label: t("tasks.guidePrepareAction"), target: "draft" } as const;
  }
}

export default function TurnGuidance(props: { info: MessageInfo; files: SnapshotFileDiff[] }) {
  const cycle = createMemo(() => collectCurrentTaskTurns(props.info.sessionID));
  const guide = createMemo(() => {
    const next = nextTurnGuide(props.info, props.files, cycle());
    if (!next) return null;
    const sid = props.info.sessionID;
    return hasActiveSubagentInCycle(cycle(), sid) ? null : next;
  });
  const offerReview = createMemo(() => guide()?.kind === "prepare" &&
    !diffReviewState(props.info.sessionID)?.result?.ok && getInternalLLMProviderModelGroups().length > 0);
  const checklist = () => {
    const current = guide();
    return current?.kind === "checklist" ? current.items : [];
  };
  const expanded = () => turnGuideState(props.info.sessionID, props.info.id) === "expanded";

  // All actions navigate. Only an explicit click in the inspector can start a
  // review, execute a test command or publish a commit.
  const open = (target: "draft" | "review" | "files") => {
    const next = guide();
    if (!next || next.kind === "checklist") return;
    const sid = props.info.sessionID;
    batch(() => {
      clearDiffReviewOpenRequest();
      openDiffInInspector(undefined, "session");
      if (target === "review") requestOpenDiffReview(sid, false);
      if (target === "draft" && next.kind === "prepare") requestSessionCommitDraft(sid, props.info.id);
    });
  };

  return (
    <Show when={guide()}>
      {(step) => (
        <div data-turn-guide={step().kind} class="flex items-start gap-2 rounded-xl bg-[var(--bg-inset)]/60 px-3 py-2 text-[12px] text-[var(--text-secondary)]">
          <ListChecks size={15} aria-hidden="true" class="mt-0.5 shrink-0 text-[var(--text-muted)]" />
          <div class="flex min-w-0 flex-1 flex-wrap items-center gap-x-3 gap-y-1">
            <Show when={actionFor(step())} fallback={
              <div class="min-w-0 flex-1">
                <button type="button" aria-expanded={expanded()} class="flex items-center gap-1 text-left cursor-pointer"
                  onClick={() => setTurnGuideState(props.info.sessionID, props.info.id, expanded() ? "collapsed" : "expanded")}>
                  {guideLabel(step())}
                  <ChevronDown size={13} class={expanded() ? "rotate-180" : ""} />
                </button>
                <Show when={expanded()}>
                  <ul class="selectable-text max-h-40 overflow-y-auto list-disc pl-5 pt-1 break-words">
                    <For each={checklist()}>{(item) => <li>{item}</li>}</For>
                  </ul>
                </Show>
              </div>
            }>
              {(action) => (<>
                <span class="mr-auto">{guideLabel(step())}</span>
                <Show when={offerReview()}>
                  <button type="button" data-guide-action="review" class="cursor-pointer hover:underline" onClick={() => open("review")} title={t("tasks.guideReviewHint")}>
                    {t("tasks.guideReview")}
                  </button>
                </Show>
                <button type="button" data-guide-action={action().target} onClick={() => open(action().target)}
                  title={action().target === "draft" ? t("tasks.guidePrepareHint") : undefined}
                  class="inline-flex items-center gap-1 cursor-pointer font-medium text-[var(--accent-primary)] hover:underline">
                  {action().label} <ArrowRight size={12} aria-hidden="true" />
                </button>
              </>)}
            </Show>
          </div>
          <button type="button" aria-label={t("tasks.guideDismiss")} title={t("tasks.guideDismiss")}
            class="shrink-0 cursor-pointer rounded p-0.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)]"
            onClick={() => setTurnGuideState(props.info.sessionID, props.info.id, "dismissed")}>
            <X size={13} />
          </button>
        </div>
      )}
    </Show>
  );
}
