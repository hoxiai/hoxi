import { createComputed, createMemo, createSignal, on, onCleanup, type Accessor } from "solid-js";
import type { SnapshotFileDiff } from "../../services/sse-types";
import { t } from "../../i18n";
import {
  activeDirectory, commitWorktreeChanges, errorMessageOf, generateSmartCommitMessage,
  isSessionTaskActive, synthesizeLocalCommitMessage, workspace,
} from "../../store/workspace";

// Both the single-repository inspector and each repository drawer use the
// same rules. An empty selection is never shorthand for "all files".
export function createDiffCommitEditor(options: {
  selected: Accessor<SnapshotFileDiff[]>;
  partial: Accessor<boolean>;
  directory?: Accessor<string | undefined>;
  repository?: Accessor<{ branch: string; headCommit?: string }>;
  relativePath?: (diff: SnapshotFileDiff) => string;
  pushing: Accessor<boolean>;
  setPushing: (value: boolean) => void;
  onSuccess: (compareURL?: string) => void;
}) {
  const [message, setMessage] = createSignal("");
  const [expanded, setExpanded] = createSignal(false);
  const [committing, setCommitting] = createSignal(false);
  const [generating, setGenerating] = createSignal(false);
  const [draftScope, setDraftScope] = createSignal("");
  const [committedHash, setCommittedHash] = createSignal<string | null>(null);
  const [error, setError] = createSignal("");
  const directory = createMemo(options.directory ?? activeDirectory);
  const scoped = () => workspace.diffScope === "session";
  const selection = createMemo(() => {
    if (!expanded()) return "";
    const id = workspace.activeSessionID || "__root__";
    const wt = options.repository?.() ?? workspace.worktreeBySession[id];
    const turn = scoped() ? workspace.messagesBySession[id]?.at(-1)?.info.id : undefined;
    return JSON.stringify([turn, wt?.headCommit, wt?.branch, scoped() || options.partial(),
      options.selected().map((d) => [d.repoDir, d.file, d.status, d.stamp, d.additions, d.deletions])]);
  });
  const needsConfirmation = () => Boolean(expanded() && draftScope() && draftScope() !== selection());
  let localDraft = false;
  let lifetime = 0;
  let messageVersion = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const invalidate = () => {
    lifetime++;
    messageVersion++;
    clearTimeout(timer);
  };
  onCleanup(invalidate);
  createComputed(on([() => workspace.activeSessionID, directory, () => workspace.diffScope], () => {
    invalidate();
    setExpanded(false);
    setGenerating(false);
    setDraftScope("");
    setMessage("");
    setError("");
    setCommittedHash(null);
  }));
  const edit = (text: string) => {
    messageVersion++;
    localDraft = false;
    if (!text.trim()) setDraftScope("");
    else if (!draftScope()) setDraftScope(selection());
    setMessage(text);
    setError("");
  };
  const confirmSelection = () => {
    if (!expanded() || !options.selected().length || committing()) return;
    messageVersion++;
    setDraftScope(selection());
    setError("");
    if (localDraft) setMessage(synthesizeLocalCommitMessage(workspace.activeSessionID, options.selected()));
  };
  const prepare = () => {
    if (!options.selected().length || committing() || options.pushing()) return;
    setExpanded(true);
    if (!message().trim()) {
      localDraft = true;
      confirmSelection();
    }
  };
  const generate = async () => {
    const diffs = options.selected();
    if (!expanded() || !diffs.length || committing() || generating() || options.pushing() || needsConfirmation()) return;
    const id = workspace.activeSessionID;
    edit(synthesizeLocalCommitMessage(id, diffs));
    const generation = messageVersion;
    const scope = lifetime;
    setGenerating(true);
    try {
      const smart = await generateSmartCommitMessage(id, diffs);
      if (generation === messageVersion && expanded() && !needsConfirmation() && smart) edit(smart);
    } finally {
      if (scope === lifetime) setGenerating(false);
    }
  };
  const disabled = () => !message().trim() || committing() || options.pushing() || !options.selected().length ||
    needsConfirmation() || (scoped() && isSessionTaskActive(workspace.activeSessionID));
  const commit = async (push = false) => {
    if (disabled() || !expanded()) return;
    const diffs = options.selected();
    const files = scoped() || options.partial()
      ? diffs.map((d) => !scoped() && options.relativePath ? options.relativePath(d) : d.file)
      : undefined;
    const target = scoped() ? activeDirectory() : directory();
    const generation = lifetime;
    messageVersion++;
    setError("");
    setCommitting(true);
    if (push) options.setPushing(true);
    try {
      const res = await commitWorktreeChanges(message().trim(), { push, directory: target, files });
      if (generation !== lifetime) return;
      if (!res.ok) throw new Error(res.message || t("inspector.diffs.commitFailed"));
      edit("");
      setDraftScope("");
      setExpanded(false);
      options.onSuccess(res.compareURL);
      clearTimeout(timer);
      setCommittedHash(res.commit || "HEAD");
      timer = setTimeout(() => setCommittedHash(null), 5000);
    } catch (err) {
      if (generation === lifetime) setError(errorMessageOf(err, t("inspector.diffs.commitFailed")));
    } finally {
      setCommitting(false);
      if (push) options.setPushing(false);
    }
  };

  return { message, edit, expanded, setExpanded, committing, generating, committedHash, error,
    disabled, prepare, generate, commit, needsConfirmation, confirmSelection };
}
