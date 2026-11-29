import 'package:flutter/foundation.dart';
import 'package:flutter/scheduler.dart';

/// Tracks which AI coding workspace screens and overlays are currently visible
/// in the foreground so in-app approval cards and OS notifications stay
/// coordinated without duplicate alerts or obstructed modals.
abstract final class WorkspaceScreenVisibility {
  static final Map<Object, int? Function()> _chatSessions = {};
  static final Map<Object, bool Function()> _attentionScreens = {};
  static final Map<Object, bool Function()> _approvalSuppressors = {};
  static final Set<Object> _inAppApprovalOverlays = <Object>{};

  /// Increments whenever tracked screen/overlay visibility changes.
  static final ValueNotifier<int> revision = ValueNotifier<int>(0);
  static bool _revisionScheduled = false;

  static void _bumpRevision() {
    try {
      final phase = SchedulerBinding.instance.schedulerPhase;
      if (phase == SchedulerPhase.idle ||
          phase == SchedulerPhase.postFrameCallbacks) {
        revision.value++;
        return;
      }
      if (_revisionScheduled) return;
      _revisionScheduled = true;
      SchedulerBinding.instance.addPostFrameCallback((_) {
        _revisionScheduled = false;
        revision.value++;
      });
    } catch (_) {
      revision.value++;
    }
  }

  static void enterChat(Object owner, {required int? Function() sessionId}) {
    _chatSessions[owner] = sessionId;
    _bumpRevision();
  }

  static void leaveChat(Object owner) {
    if (_chatSessions.remove(owner) != null) {
      _bumpRevision();
    }
  }

  static void enterAttention(Object owner, {required bool Function() visible}) {
    _attentionScreens[owner] = visible;
    _bumpRevision();
  }

  static void leaveAttention(Object owner) {
    if (_attentionScreens.remove(owner) != null) {
      _bumpRevision();
    }
  }

  static void enterApprovalSuppressor(
    Object owner, {
    bool Function()? active,
  }) {
    _approvalSuppressors[owner] = active ?? () => true;
    _bumpRevision();
  }

  static void leaveApprovalSuppressor(Object owner) {
    if (_approvalSuppressors.remove(owner) != null) {
      _bumpRevision();
    }
  }

  static void enterInAppApprovalOverlay(Object owner) {
    _inAppApprovalOverlays.add(owner);
  }

  static void leaveInAppApprovalOverlay(Object owner) {
    _inAppApprovalOverlays.remove(owner);
  }

  static bool isViewingSession(int sessionId) {
    if (sessionId <= 0) return false;
    return _chatSessions.values.any((getter) => getter() == sessionId);
  }

  static bool get isViewingAnyChat =>
      _chatSessions.values.any((getter) => getter() != null);

  static bool get isViewingAttention =>
      _attentionScreens.values.any((visible) => visible());

  static bool get isApprovalOverlaySuppressed =>
      _approvalSuppressors.values.any((active) => active());

  static bool get isInAppApprovalOverlayActive =>
      _inAppApprovalOverlays.isNotEmpty;

  static void resetForTesting() {
    _chatSessions.clear();
    _attentionScreens.clear();
    _approvalSuppressors.clear();
    _inAppApprovalOverlays.clear();
    _revisionScheduled = false;
  }
}
