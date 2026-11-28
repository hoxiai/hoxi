import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../../../core/network/api_exception.dart';
import '../../../../core/storage/node_request_guard.dart';
import '../../../../core/storage/storage_service.dart';
import '../../data/hoxi_workspace_adapter.dart';
import '../../models/code_sandbox_merge.dart';
import 'ai_workspace_controller.dart';

typedef SandboxMergeTurn = ({
  int generation,
  int sessionId,
  String directory,
  String messageId,
});

SandboxMergeTurn? sandboxMergeTurn(AiWorkspaceState state, int generation) {
  final session = state.currentSession;
  final latest = state.chatHistory.lastOrNull;
  if (session == null ||
      session.workDir.isEmpty ||
      !(session.isolationMode == 'worktree' ||
          session.isolationMode == 'multi_worktree' ||
          session.workDir
              .replaceAll(r'\', '/')
              .contains('/.hoxi/worktrees/')) ||
      state.isLoading ||
      state.isDevelopmentClosed ||
      state.isAiThinking ||
      state.isStreamReconnecting ||
      state.pendingApproval != null ||
      state.currentSessionQueuedPrompts.isNotEmpty ||
      state.hasActiveConvoyOrSubagent ||
      _interruptedStages.contains(state.currentStage) ||
      _interruptedStages.contains(state.latestInstruction?.status) ||
      latest == null ||
      latest.isUser ||
      latest.isStreaming ||
      latest.id.isEmpty ||
      latest.id.startsWith('stream-') ||
      latest.id == 'welcome') {
    return null;
  }
  return (
    generation: generation,
    sessionId: session.id,
    directory: session.workDir,
    messageId: latest.id,
  );
}

const _interruptedStages = {
  'failed',
  'error',
  'stopped',
  'cancelled',
  'interrupted',
};

final codeSandboxMergeStatusProvider = FutureProvider.autoDispose
    .family<CodeSandboxMergeStatus, SandboxMergeTurn>((ref, turn) {
      return ref
          .watch(hoxiWorkspaceAdapterProvider)
          .getSandboxMergeStatus(turn.sessionId, turn.directory);
    }, retry: (count, error) => null);

final codeSandboxMergeControllerProvider = Provider(
  CodeSandboxMergeController.new,
);

enum SandboxMergeOutcome { merged, changed, stale }

class CodeSandboxMergeController {
  final Ref _ref;

  CodeSandboxMergeController(this._ref);

  bool isCurrent(SandboxMergeTurn turn) {
    final node = StorageService.activeNodeContext;
    return _ref.mounted &&
        node.isHoxi &&
        sandboxMergeTurn(
              _ref.read(aiWorkspaceControllerProvider),
              node.generation,
            ) ==
            turn;
  }

  Future<SandboxMergeOutcome> confirm(
    SandboxMergeTurn turn,
    CodeSandboxMergeStatus reviewed,
    String message, {
    required bool Function() isScreenCurrent,
  }) async {
    if (!isScreenCurrent() || !isCurrent(turn)) {
      return SandboxMergeOutcome.stale;
    }
    final request = NodeRequestGuard(_ref.read(hoxiWorkspaceAdapterProvider));
    bool isCurrentRequest() =>
        isScreenCurrent() &&
        isCurrent(turn) &&
        request.isCurrent(_ref.read(hoxiWorkspaceAdapterProvider));

    final fresh = await request.repository.getSandboxMergeStatus(
      turn.sessionId,
      turn.directory,
    );
    if (!isCurrentRequest()) return SandboxMergeOutcome.stale;
    final review = fresh.review;
    if (review == null || !fresh.canMerge || fresh != reviewed) {
      return SandboxMergeOutcome.changed;
    }
    try {
      await request.repository.mergeSandbox(
        turn.sessionId,
        turn.directory,
        review,
        message.trim(),
      );
    } on ApiException catch (error) {
      if (error.data case {
        'code': 'merge_review_changed',
      } when error.code == 409) {
        return isCurrentRequest()
            ? SandboxMergeOutcome.changed
            : SandboxMergeOutcome.stale;
      }
      rethrow;
    }
    return isCurrentRequest()
        ? SandboxMergeOutcome.merged
        : SandboxMergeOutcome.stale;
  }
}
