import { createMemo, Show } from "solid-js";
import { Monitor } from "lucide-solid";
import { computerActivityFor, computerProjectName, computerSessionTitle } from "../../store/workspace";
import { computerStatusLabel } from "./computer-activity";

export default function ComputerActivityMark(props: { sessionID?: string; directory?: string; projectID?: string }) {
  const label = createMemo(() => {
    const g = computerActivityFor(props);
    return g && `${computerProjectName(g)} → ${g.app.name} · ${computerStatusLabel(g)}\n${computerSessionTitle(g)}`;
  });
  return (
    <Show when={label()}>
      <span role="img" aria-label={label()} title={label()} class="inline-flex shrink-0 text-[var(--accent-primary)] motion-safe:animate-pulse">
        <Monitor size={13} />
      </span>
    </Show>
  );
}
