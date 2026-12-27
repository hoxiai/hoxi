package orchestration

import (
	"fmt"
	"strings"
)

func isPrerequisiteMergeConflictError(errText string) bool {
	lower := strings.ToLower(strings.TrimSpace(errText))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "could not combine prerequisite changes") &&
		strings.Contains(lower, "merge conflict")
}

func hasPrerequisiteMergeConflict(plan Plan) bool {
	for _, task := range plan.Tasks {
		if task.Status == StatusFailed && isPrerequisiteMergeConflictError(task.Error) {
			return true
		}
	}
	return false
}

func formatTaskWorktreeRef(plan Plan, task TaskState) string {
	sid := strings.TrimSpace(task.SessionID)
	if sid == "" {
		return ""
	}
	taskDir := taskStateWorkspaceDir(plan.Directory, task)
	base := plan.baseCommitForDir(taskDir)
	if len(base) > 12 {
		base = base[:12]
	}
	if base != "" {
		return fmt.Sprintf("session `%s`, branch `hoxi/%s`, base `%s`, worktree `%s`", sid, sid, base, taskWorktreeDisplayPath(plan.Directory, task))
	}
	return fmt.Sprintf("session `%s`, branch `hoxi/%s`, worktree `%s`", sid, sid, taskWorktreeDisplayPath(plan.Directory, task))
}

func buildParentFinalizePrompt(plan Plan) string {
	if reason := strings.TrimSpace(plan.MergeError); plan.Status == StatusSucceeded && reason != "" {
		// A missing worktree or refused workspace grant is not a merge
		// conflict. Never instruct the parent to bypass a failed preflight.
		if !strings.HasPrefix(reason, "merge conflict:") {
			return fmt.Sprintf("The subtasks of convoy %s succeeded, but automatic merge failed: %s\nDo not manually integrate changes or modify the workspace. Report the failure and ask the user to review the worktrees and access permissions.", plan.ID, clip(reason, 1200))
		}
		return buildConflictResolutionPrompt(plan)
	}
	if plan.Status == StatusFailed && plan.Isolated && hasPrerequisiteMergeConflict(plan) {
		return buildPrerequisiteConflictPrompt(plan)
	}
	return buildCompletionWrapUpPrompt(plan)
}

const inspectWorktreeChanges = "Use `git -C <worktree> diff <base> --` with that worktree's base commit and `git -C <worktree> ls-files --others --exclude-standard` for untracked files. Compare with the current workspace HEAD before integrating."

func buildCompletionWrapUpPrompt(plan Plan) string {
	var b strings.Builder
	title := strings.TrimSpace(plan.Title)
	if title == "" {
		title = plan.ID
	}
	fmt.Fprintf(&b, "The parallel subtask convoy %q (%s) has finished with status: %s.\n", title, plan.ID, plan.Status)
	switch {
	case plan.Status == StatusSucceeded && plan.MergedAt > 0:
		if planHasMultipleWorkspaceRoots(plan) {
			b.WriteString("Leaf subtask changes were merged into this session's workspace and each corresponding additional workspace folder. Subtask transcripts are retained, and worktrees with uncommitted changes are kept.\n")
		} else {
			b.WriteString("Leaf subtask changes were merged into this session's workspace. Subtask transcripts are retained, and worktrees with uncommitted changes are kept.\n")
		}
	case plan.Status == StatusSucceeded && !plan.Isolated:
		b.WriteString("All subtasks ran sequentially in this shared workspace, so their changes are already present here.\n")
	case plan.Status == StatusSucceeded && plan.Isolated:
		b.WriteString("All subtasks succeeded in isolated worktrees (auto-merge was disabled; changes remain in each subtask's worktree).\n")
	default:
		if plan.Isolated {
			b.WriteString("One or more subtasks did not succeed; subtask worktrees were NOT auto-merged into this workspace.\n")
			b.WriteString("IMPORTANT: If you manually integrate changes from succeeded subtask worktrees, perform a 3-way semantic merge. " + inspectWorktreeChanges + " NEVER blindly copy whole files (`cp` / `shutil.copy`) over this workspace.\n")
		} else {
			b.WriteString("One or more subtasks did not succeed. Review the current workspace state carefully.\n")
		}
	}
	b.WriteString("\nSubtask outcomes:\n")
	for _, task := range plan.Tasks {
		label := strings.TrimSpace(task.Title)
		if label != "" && label != task.ID {
			fmt.Fprintf(&b, "- **%s** (%s) [%s]", task.ID, label, strings.ToUpper(task.Status))
		} else {
			fmt.Fprintf(&b, "- **%s** [%s]", task.ID, strings.ToUpper(task.Status))
		}
		if sid := strings.TrimSpace(task.SessionID); sid != "" {
			if plan.Isolated && plan.MergedAt == 0 && task.Status == StatusSucceeded {
				fmt.Fprintf(&b, " (%s)", formatTaskWorktreeRef(plan, task))
			} else {
				fmt.Fprintf(&b, " (session `%s`)", sid)
			}
		}
		detail := strings.TrimSpace(task.Summary)
		if detail == "" {
			detail = strings.TrimSpace(task.Error)
		}
		if detail == "" {
			detail = "(no summary)"
		}
		fmt.Fprintf(&b, ": %s\n", detail)
	}
	if plan.Status == StatusSucceeded {
		b.WriteString("\nPlease wrap up this main task: review the completed subtask outcomes, run any final integration verification needed, and deliver a concise final summary to the user in the same language as this conversation.")
	} else {
		b.WriteString("\nPlease review the subtask failures and completed work, report the current status clearly to the user in the same language as this conversation, and advise or take the appropriate next step.")
	}
	return b.String()
}

func buildConflictResolutionPrompt(plan Plan) string {
	var b strings.Builder
	title := strings.TrimSpace(plan.Title)
	if title == "" {
		title = plan.ID
	}
	fmt.Fprintf(&b, "All subtasks in the convoy %q (%s) succeeded, but automatic 3-way merge into this session's workspace failed:\n", title, plan.ID)
	b.WriteString("<convoy_merge_conflict>\n")
	b.WriteString(clip(strings.TrimSpace(plan.MergeError), 1200))
	b.WriteString("\n</convoy_merge_conflict>\n\n")
	b.WriteString("Subtask worktrees to integrate into this workspace:\n")
	for _, task := range plan.Tasks {
		if task.Status != StatusSucceeded || strings.TrimSpace(task.SessionID) == "" {
			continue
		}
		detail := strings.TrimSpace(task.Summary)
		if detail == "" {
			detail = clip(strings.TrimSpace(task.Prompt), 180)
		}
		fmt.Fprintf(&b, "- **%s** (%s): %s\n", task.ID, formatTaskWorktreeRef(plan, task), detail)
	}
	b.WriteString("\nIMPORTANT: " + inspectWorktreeChanges + " NEVER blindly overwrite workspace files with raw file copies (`cp` / `shutil.copy`), because this workspace may contain newer commits since the worktrees were created.")
	b.WriteString("\nPlease inspect the diffs across those subtask worktrees/branches, semantically integrate all of their changes into the current workspace without losing any subtask's work or newer workspace commits, run the relevant tests to verify, and summarize the final result to the user in the same language as this conversation.")
	return b.String()
}

func buildPrerequisiteConflictPrompt(plan Plan) string {
	var b strings.Builder
	title := strings.TrimSpace(plan.Title)
	if title == "" {
		title = plan.ID
	}
	fmt.Fprintf(&b, "The parallel subtask convoy %q (%s) stopped with status: failed because combining prerequisite subtask worktrees encountered a merge conflict:\n", title, plan.ID)
	b.WriteString("<convoy_merge_conflict>\n")
	for _, task := range plan.Tasks {
		if task.Status == StatusFailed && isPrerequisiteMergeConflictError(task.Error) {
			fmt.Fprintf(&b, "[%s] %s\n", task.ID, clip(strings.TrimSpace(task.Error), 1200))
		}
	}
	b.WriteString("</convoy_merge_conflict>\n\n")
	b.WriteString("Because a dependent task failed to combine prerequisites, subtask worktrees were NOT auto-merged into this workspace.\n\n")

	b.WriteString("Succeeded subtask worktrees to integrate:\n")
	for _, task := range plan.Tasks {
		if task.Status != StatusSucceeded || strings.TrimSpace(task.SessionID) == "" {
			continue
		}
		detail := strings.TrimSpace(task.Summary)
		if detail == "" {
			detail = clip(strings.TrimSpace(task.Prompt), 180)
		}
		fmt.Fprintf(&b, "- **%s** (%s): %s\n", task.ID, formatTaskWorktreeRef(plan, task), detail)
	}

	b.WriteString("\nRemaining unfinished/failed/blocked tasks:\n")
	for _, task := range plan.Tasks {
		if task.Status == StatusSucceeded {
			continue
		}
		label := strings.TrimSpace(task.Title)
		if label != "" && label != task.ID {
			fmt.Fprintf(&b, "- **%s** (%s) [%s]", task.ID, label, strings.ToUpper(task.Status))
		} else {
			fmt.Fprintf(&b, "- **%s** [%s]", task.ID, strings.ToUpper(task.Status))
		}
		if errText := strings.TrimSpace(task.Error); errText != "" {
			fmt.Fprintf(&b, " — error: %s", clip(errText, 400))
		}
		fmt.Fprintf(&b, "\n  Objective: %s\n", clip(strings.TrimSpace(task.Prompt), 500))
	}

	b.WriteString("\nIMPORTANT: " + inspectWorktreeChanges + " NEVER blindly copy whole files (`cp` / `shutil.copy`) from worktrees over this workspace, or you will silently overwrite newer commits or sibling edits.")
	b.WriteString("\nPlease semantically integrate the succeeded subtask diffs into this workspace without losing any subtask's work or newer workspace commits, complete the remaining failed/blocked integration work and verification, and deliver a concise summary to the user in the same language as this conversation.")
	return b.String()
}
