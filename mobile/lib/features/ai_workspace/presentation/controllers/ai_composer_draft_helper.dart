import 'dart:async';

import '../../../../core/storage/active_node_context.dart';
import '../../../../core/storage/storage_service.dart';
import '../../../../shared/utils/local_file_bridge.dart';
import '../../models/code_instruction_options.dart';
import 'ai_workspace_controller.dart';

/// Immutable snapshot of composer inputs captured right before optimistic clear.
class AiComposerSendSnapshot {
  const AiComposerSendSnapshot({
    required this.sessionId,
    required this.node,
    required this.rawText,
    required this.imageDataUrl,
    required this.documents,
    required this.attachedFiles,
    required this.options,
    required this.clearText,
  });

  final int sessionId;
  final ActiveNodeContext node;
  final String rawText;
  final String? imageDataUrl;
  final List<LocalPickedDocument> documents;
  final List<String> attachedFiles;
  final CodeInstructionOptions options;
  final bool clearText;

  bool get hasAttachments =>
      (imageDataUrl?.trim().isNotEmpty ?? false) ||
      documents.isNotEmpty ||
      attachedFiles.isNotEmpty;
}

/// Pre-flight guard aligned with [AiWorkspaceController.sendMessage] so we never
/// optimistically clear the composer when sending is blocked synchronously.
bool canDispatchAiComposerSend(
  AiWorkspaceState state, {
  required bool isHoxi,
  required bool bypassQueue,
}) {
  if (state.currentSession == null || state.isDevelopmentClosed) return false;
  if (isHoxi && state.pendingPromptRecord != null) return false;
  if (bypassQueue && state.isSending) return false;
  return true;
}

/// Optimistically clears composer inputs & persisted draft before awaiting
/// [AiWorkspaceController.sendMessage], and restores only on a definite
/// failure where no pending/admitted server request exists and the user has not
/// started composing a new message.
Future<void> dispatchAiComposerPrompt({
  required AiWorkspaceState Function() readState,
  required AiWorkspaceController controller,
  required String prompt,
  required bool clearText,
  required bool bypassQueue,
  required AiComposerSendSnapshot Function(int sessionId, ActiveNodeContext node)
  captureSnapshot,
  required void Function(int sessionId) clearComposerImmediately,
  required bool Function(int sessionId) isSameMountedSession,
  required bool Function() canRestoreIntoComposer,
  required void Function(AiComposerSendSnapshot snapshot) restoreIntoComposer,
}) async {
  final wsState = readState();
  if (!canDispatchAiComposerSend(
    wsState,
    isHoxi: StorageService.isActiveHoxi,
    bypassQueue: bypassQueue,
  )) {
    return;
  }
  final sessionId = wsState.currentSession!.id;
  final snapshot = captureSnapshot(sessionId, StorageService.activeNodeContext);
  clearComposerImmediately(sessionId);
  if (clearText) {
    unawaited(StorageService.saveCodeInstructionDraft(sessionId, ''));
  }
  final sent = await controller.sendMessage(
    prompt,
    options: snapshot.options,
    imageDataUrl: snapshot.imageDataUrl,
    attachedFiles: snapshot.attachedFiles,
    localDocuments: snapshot.documents,
    bypassQueue: bypassQueue,
  );
  if (sent) return;
  await restoreAiComposerDraftIfSafe(
    snapshot: snapshot,
    isSameMountedSession: () => isSameMountedSession(sessionId),
    hasActivePendingPromptOnSession: () {
      final latest = readState();
      return latest.currentSession?.id == sessionId &&
          latest.pendingPromptRecord != null;
    },
    hasPersistedPendingPrompt: (id) =>
        controller.hasPendingPromptForSession(id, node: snapshot.node),
    canRestoreIntoComposer: canRestoreIntoComposer,
    restoreIntoComposer: () => restoreIntoComposer(snapshot),
  );
}

/// Restores composer text/attachments (or persisted draft) only after a definite
/// send failure where the request was not admitted/locked on the server and the
/// user has not already started entering a new message.
Future<void> restoreAiComposerDraftIfSafe({
  required AiComposerSendSnapshot snapshot,
  required bool Function() isSameMountedSession,
  required bool Function() hasActivePendingPromptOnSession,
  required Future<bool> Function(int sessionId) hasPersistedPendingPrompt,
  required bool Function() canRestoreIntoComposer,
  required void Function() restoreIntoComposer,
}) async {
  if (!StorageService.isCurrentNode(snapshot.node)) return;
  if (isSameMountedSession()) {
    if (hasActivePendingPromptOnSession()) return;
    if (!canRestoreIntoComposer()) return;
    restoreIntoComposer();
    return;
  }
  if (!snapshot.clearText || snapshot.rawText.isEmpty) return;
  if (await hasPersistedPendingPrompt(snapshot.sessionId)) return;
  if (!StorageService.isCurrentNode(snapshot.node)) return;
  if (StorageService.getCodeInstructionDraft(snapshot.sessionId).isEmpty) {
    await StorageService.saveCodeInstructionDraft(
      snapshot.sessionId,
      snapshot.rawText,
    );
  }
}
