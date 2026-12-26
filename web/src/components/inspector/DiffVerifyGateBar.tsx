// web/src/components/inspector/DiffVerifyGateBar.tsx
import { createEffect, createMemo, createSignal, on, onCleanup, Show } from "solid-js";
import { FlaskConical, LoaderCircle, Square } from "lucide-solid";
import {
  buildWorktreeVerifyFailurePrompt,
  computeDiffReviewFingerprint,
  fetchWorktreeVerifyState,
  isSessionBusy,
  startWorktreeVerify,
  stopWorktreeVerifyRun,
  submitSessionPrompt,
  watchWorktreeVerify,
  workspace,
  worktreeVerifyState,
} from "../../store/workspace";
import { t } from "../../i18n";

export default function DiffVerifyGateBar(props: {
  sessionKey: string;
  sessionID?: string | null;
  directory?: string;
  visible: boolean;
}) {
  const [verifyBusy, setVerifyBusy] = createSignal(false);
  const verifyState = createMemo(() => worktreeVerifyState(props.sessionKey, props.directory));
  const diffSignature = createMemo(() =>
    props.visible ? computeDiffReviewFingerprint(workspace.worktreeDiffsBySession[props.sessionKey] ?? []) : ""
  );

  createEffect(
    on(
      () => [props.sessionKey, props.directory, props.visible] as const,
      ([key, dir, visible]) => {
        if (!visible || !dir) return;
        void fetchWorktreeVerifyState(key, dir).catch(() => {});
      }
    )
  );

  createEffect(
    on(
      () => [props.sessionKey, props.directory, props.visible, diffSignature()] as const,
      ([key, dir, visible, sig], prev) => {
        if (!visible || !dir || !prev?.[2] || prev[0] !== key || prev[1] !== dir || prev[3] === sig) return;
        const st = verifyState();
        if (
          st &&
          (st.lastTestStatus === "succeeded" || st.lastTestStatus === "failed") &&
          !st.testStale
        ) {
          void fetchWorktreeVerifyState(key, dir, { diffSignature: sig }).catch(() => {});
        }
      }
    )
  );

  createEffect(() => {
    const st = verifyState();
    const running = st?.runStatus === "running" || st?.setupStatus === "running";
    if (!props.visible || !running) return;
    onCleanup(watchWorktreeVerify(props.sessionKey, props.directory));
  });

  const onRunVerifyTests = async () => {
    const dir = props.directory;
    if (verifyBusy() || !dir) return;
    setVerifyBusy(true);
    try {
      await startWorktreeVerify({ sessionID: props.sessionKey, directory: dir, kind: "test" });
    } catch (err) {
      console.error("startWorktreeVerify(test) failed:", err);
    } finally {
      setVerifyBusy(false);
    }
  };

  const onStopVerifyTests = async () => {
    if (verifyBusy()) return;
    setVerifyBusy(true);
    try {
      await stopWorktreeVerifyRun(props.sessionKey, props.directory);
    } catch (err) {
      console.error("stopWorktreeVerifyRun failed:", err);
    } finally {
      setVerifyBusy(false);
    }
  };

  const onSendVerifyFailureToAI = () => {
    const st = verifyState();
    const sid = props.sessionID;
    if (!st || !sid || isSessionBusy(sid) || stale() || isTesting() || st.lastTestStatus !== "failed") return;
    void submitSessionPrompt(
      buildWorktreeVerifyFailurePrompt({
        kind: "test",
        command: st.lastTestCommand || st.testCommand,
        output: st.lastTestOutput || st.output || "",
        exitCode: st.lastTestExitCode || st.exitCode,
      }),
      sid
    );
  };

  const isTesting = () =>
    verifyState()?.activeKind === "test" && verifyState()?.runStatus === "running";
  const lastStatus = () => verifyState()?.lastTestStatus || "";
  const stale = () => {
    const st = verifyState();
    return Boolean(st?.testStale || (st?.lastTestCommand && st.testCommand !== st.lastTestCommand));
  };

  return (
    <Show when={props.visible && verifyState()?.testCommand}>
      {(testCmd) => (
        <div class="shrink-0 mx-2.5 my-1 flex items-center justify-between gap-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-inset)]/70 px-2.5 py-1 text-[11px]">
          <div class="flex items-center gap-1.5 min-w-0">
            <Show
              when={!isTesting()}
              fallback={
                <LoaderCircle size={11.5} class="shrink-0 animate-spin text-[var(--accent-primary)]" />
              }
            >
              <FlaskConical
                size={11.5}
                class={
                  lastStatus() === "succeeded" && !stale()
                    ? "shrink-0 text-[var(--ok-text)]"
                    : lastStatus() === "failed" && !stale()
                      ? "shrink-0 text-[var(--danger-text)]"
                      : stale()
                        ? "shrink-0 text-[var(--warn-text)]"
                        : "shrink-0 text-[var(--text-muted)]"
                }
              />
            </Show>
            <span
              class={`truncate font-medium ${
                isTesting()
                  ? "text-[var(--accent-primary)]"
                  : lastStatus() === "succeeded" && !stale()
                    ? "text-[var(--ok-text)]"
                    : lastStatus() === "failed" && !stale()
                      ? "text-[var(--danger-text)]"
                      : stale()
                        ? "text-[var(--warn-text)]"
                        : "text-[var(--text-secondary)]"
              }`}
              title={testCmd()}
            >
              {isTesting()
                ? t("inspector.diffs.verifyGateRunning")
                : lastStatus() === "succeeded" && !stale()
                  ? t("inspector.diffs.verifyGatePassed")
                  : stale()
                    ? t("inspector.diffs.verifyGatePassedStale")
                    : lastStatus() === "failed"
                      ? t("inspector.diffs.verifyGateFailed", {
                          code: verifyState()?.lastTestExitCode || verifyState()?.exitCode || 1,
                        })
                      : t("inspector.diffs.verifyGateNotRun")}
            </span>
          </div>
          <div class="flex items-center gap-1 shrink-0">
            <Show when={lastStatus() === "failed" && !stale() && !isTesting() && props.sessionID}>
              <button
                type="button"
                disabled={isSessionBusy(props.sessionID ?? null)}
                onClick={onSendVerifyFailureToAI}
                class="hoxi-press rounded-md border border-[var(--danger-border)] bg-[var(--danger-surface)] px-1.5 py-0.5 text-[10.5px] font-medium text-[var(--danger-text)] hover:opacity-90 disabled:opacity-40 cursor-pointer"
              >
                {t("inspector.diffs.verifyGateFixBtn")}
              </button>
            </Show>
            <Show
              when={!isTesting()}
              fallback={
                <button
                  type="button"
                  disabled={verifyBusy()}
                  onClick={() => void onStopVerifyTests()}
                  class="hoxi-press inline-flex items-center gap-1 rounded-md bg-[var(--bg-panel)] px-1.5 py-0.5 text-[10.5px] font-medium text-[var(--danger-text)] hover:bg-[var(--bg-hover)] disabled:opacity-40 cursor-pointer"
                >
                  <Square size={9} />
                  <span>{t("inspector.diffs.verifyGateStopBtn")}</span>
                </button>
              }
            >
              <button
                type="button"
                disabled={verifyBusy()}
                onClick={() => void onRunVerifyTests()}
                class="hoxi-press inline-flex items-center gap-1 rounded-md bg-[var(--bg-panel)] px-2 py-0.5 text-[10.5px] font-medium text-[var(--text-primary)] hover:bg-[var(--bg-hover)] disabled:opacity-40 cursor-pointer"
              >
                <FlaskConical size={10} />
                <span>{t("inspector.diffs.verifyGateRunBtn")}</span>
              </button>
            </Show>
          </div>
        </div>
      )}
    </Show>
  );
}
