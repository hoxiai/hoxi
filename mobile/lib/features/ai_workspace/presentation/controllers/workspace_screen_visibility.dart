/// Tracks which AI coding workspace screens are currently visible in the
/// foreground so notifications stay silent when the user is already watching
/// that session or the approval queue.
abstract final class WorkspaceScreenVisibility {
  static final Map<Object, int? Function()> _chatSessions = {};
  static final Map<Object, bool Function()> _attentionScreens = {};

  static void enterChat(Object owner, {required int? Function() sessionId}) {
    _chatSessions[owner] = sessionId;
  }

  static void leaveChat(Object owner) {
    _chatSessions.remove(owner);
  }

  static void enterAttention(Object owner, {required bool Function() visible}) {
    _attentionScreens[owner] = visible;
  }

  static void leaveAttention(Object owner) {
    _attentionScreens.remove(owner);
  }

  static bool isViewingSession(int sessionId) {
    if (sessionId <= 0) return false;
    return _chatSessions.values.any((getter) => getter() == sessionId);
  }

  static bool get isViewingAnyChat =>
      _chatSessions.values.any((getter) => getter() != null);

  static bool get isViewingAttention =>
      _attentionScreens.values.any((visible) => visible());

  static void resetForTesting() {
    _chatSessions.clear();
    _attentionScreens.clear();
  }
}
