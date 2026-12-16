import { createEffect, createSignal, on, onCleanup } from "solid-js";
import { t } from "../../i18n";
import { agyChannelResetRevision, fetchAgyChannel } from "../../store/workspace";

type Phase = "checking" | "paused" | "probing" | "ready" | "standalone" | "unknown";

// Mounted only for an actionable region error whose selected runtime may use
// agy. The transcript describes a past turn; the runner owns the live deadline.
export function AgyRetryButton(props: {
  messageID: string; sessionID: string; geminiModel?: string; modelID: string;
  busy: boolean; class: string; onRetry: () => Promise<void>;
}) {
  const [phase, setPhase] = createSignal<Phase>("checking");
  const [seconds, setSeconds] = createSignal(0);
  const [sending, setSending] = createSignal(false);
  let activate: () => void;

  createEffect(on(() => [props.messageID, props.sessionID, props.modelID, props.geminiModel, agyChannelResetRevision()], () => {
    let live = true, reading = false;
    let timer: ReturnType<typeof setTimeout>;
    const refresh = async (retry = false) => {
      if (reading || !live) return;
      clearTimeout(timer);
      reading = true;
      setPhase("checking");
      let status;
      try {
        status = await fetchAgyChannel(undefined, props.geminiModel);
      } catch {
        if (live) setPhase("unknown");
        return;
      } finally {
        reading = false;
      }
      if (!live) return;
      if (status.usesAgy !== false) {
        if (status.probing) {
          setPhase("probing");
          timer = setTimeout(() => void refresh(), 3000);
          return;
        }
        if (status.cooldownUntil > Date.now()) {
          const tick = () => {
            const ms = status.cooldownUntil - Date.now();
            if (ms <= 0) { void refresh(); return; }
            setSeconds(Math.ceil(ms / 1000));
            timer = setTimeout(tick, Math.min(ms, 1000));
          };
          setPhase("paused");
          tick();
          return;
        }
      }
      setPhase(status.usesAgy === false ? "standalone" : "ready");
      if (retry && !props.busy && !sending()) {
        setSending(true);
        try { await props.onRetry(); } finally { setSending(false); }
      }
    };
    // Recheck before sending: another session may have claimed the probe
    // since this card became ready. A status refresh alone never sends text.
    activate = () => void refresh(phase() === "ready" || phase() === "standalone");
    const onFocus = () => void refresh();
    window.addEventListener("focus", onFocus);
    void refresh();
    onCleanup(() => {
      live = false;
      clearTimeout(timer);
      window.removeEventListener("focus", onFocus);
    });
  }));

  const label = () => {
    switch (phase()) {
      case "paused": return t("timeline.agyCooldownRemaining", { time: `${Math.floor(seconds() / 60)}:${String(seconds() % 60).padStart(2, "0")}` });
      case "probing": return t("settings.cliProbing");
      case "checking": return t("timeline.agyCheckingChannel");
      case "unknown": return t("timeline.agyRefreshChannel");
      case "standalone": return t("timeline.retryWithModel", { model: props.modelID });
      case "ready": return t("timeline.agyRetry");
    }
  };
  return <button type="button" class={`${props.class} tabular-nums disabled:cursor-not-allowed`}
    disabled={props.busy || sending() || (phase() !== "ready" && phase() !== "standalone" && phase() !== "unknown")}
    onClick={() => activate()}>{label()}</button>;
}
