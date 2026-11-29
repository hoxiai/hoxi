class TaskAttentionAction {
  final String type;
  final String label;
  final String method;
  final String path;
  final bool requiresConfirmation;

  const TaskAttentionAction({
    required this.type,
    required this.label,
    required this.method,
    required this.path,
    required this.requiresConfirmation,
  });

  factory TaskAttentionAction.fromJson(Map<String, dynamic> json) {
    return TaskAttentionAction(
      type: (json['type'] ?? '').toString(),
      label: (json['label'] ?? '').toString(),
      method: (json['method'] ?? '').toString(),
      path: (json['path'] ?? '').toString(),
      requiresConfirmation: json['requiresConfirmation'] == true,
    );
  }
}

class TaskAttention {
  final String id;
  final String type;
  final String severity;
  final String title;
  final String summary;
  final int sessionId;
  final int taskId;
  final int approvalId;
  final DateTime? updatedAt;
  final DateTime? expiresAt;
  final List<TaskAttentionAction> actions;
  final List<String> questionOptions;
  final String questionText;
  final String reasonCode;
  final String sessionTitle;
  final String projectName;
  final bool isPatch;
  final bool isPlanConsent;
  final bool isComplexQuestion;
  final bool canAnswerByVoice;
  final bool allowsCustomVoiceAnswer;

  const TaskAttention({
    required this.id,
    required this.type,
    required this.severity,
    required this.title,
    required this.summary,
    required this.sessionId,
    required this.taskId,
    required this.approvalId,
    required this.updatedAt,
    required this.actions,
    this.expiresAt,
    this.questionOptions = const [],
    this.questionText = '',
    this.reasonCode = '',
    this.sessionTitle = '',
    this.projectName = '',
    this.isPatch = false,
    this.isPlanConsent = false,
    this.isComplexQuestion = false,
    this.canAnswerByVoice = false,
    this.allowsCustomVoiceAnswer = false,
  });

  bool get isQuestion =>
      id.startsWith('hoxi_question:') || type == 'question_pending';

  bool get isCritical => severity == 'error';

  /// Patch reviews, plan consents, and multi-part/freeform questions must be
  /// completed inside the session rather than one-tap approved from a banner.
  bool get requiresSessionReview =>
      isPatch || isPlanConsent || isComplexQuestion;

  static DateTime? _parseTimestamp(dynamic raw) {
    if (raw is num && raw > 0) {
      final ms = raw > 1000000000000 ? raw.toInt() : (raw * 1000).toInt();
      return DateTime.fromMillisecondsSinceEpoch(ms);
    }
    if (raw is String && raw.trim().isNotEmpty) {
      final trimmed = raw.trim();
      final asNum = num.tryParse(trimmed);
      if (asNum != null && asNum > 0) {
        final ms = asNum > 1000000000000
            ? asNum.toInt()
            : (asNum * 1000).toInt();
        return DateTime.fromMillisecondsSinceEpoch(ms);
      }
      return DateTime.tryParse(trimmed);
    }
    return null;
  }

  factory TaskAttention.fromJson(Map<String, dynamic> json) {
    final actions = json['actions'] as List<dynamic>? ?? const [];
    final rawOptions = json['questionOptions'] as List<dynamic>? ?? const [];
    return TaskAttention(
      id: (json['id'] ?? '').toString(),
      type: (json['type'] ?? '').toString(),
      severity: (json['severity'] ?? '').toString(),
      title: (json['title'] ?? '').toString(),
      summary: (json['summary'] ?? '').toString(),
      sessionId: (json['sessionId'] as num?)?.toInt() ?? 0,
      taskId: (json['taskId'] as num?)?.toInt() ?? 0,
      approvalId: (json['approvalId'] as num?)?.toInt() ?? 0,
      updatedAt: _parseTimestamp(json['updatedAt']),
      expiresAt: _parseTimestamp(json['expiresAt'] ?? json['expires_at']),
      actions: actions
          .whereType<Map>()
          .map(
            (item) =>
                TaskAttentionAction.fromJson(item.cast<String, dynamic>()),
          )
          .toList(),
      questionOptions: rawOptions
          .map((e) => e.toString().trim())
          .where((s) => s.isNotEmpty)
          .toList(),
      questionText: (json['questionText'] ?? '').toString(),
      reasonCode: (json['reasonCode'] ?? json['reason_code'] ?? '')
          .toString()
          .trim(),
      sessionTitle: (json['sessionTitle'] ?? json['session_title'] ?? '')
          .toString()
          .trim(),
      projectName: (json['projectName'] ?? json['project_name'] ?? '')
          .toString()
          .trim(),
      isPatch: json['isPatch'] == true || json['is_patch'] == true,
      isPlanConsent: json['isPlanConsent'] == true,
      isComplexQuestion:
          json['isComplexQuestion'] == true ||
          json['is_complex_question'] == true,
      canAnswerByVoice: json['canAnswerByVoice'] == true,
      allowsCustomVoiceAnswer: json['allowsCustomVoiceAnswer'] == true,
    );
  }
}

List<TaskAttention> parseTaskAttentionList(Map<String, dynamic>? data) {
  final items = data?['items'] as List<dynamic>? ?? const [];
  return items
      .whereType<Map>()
      .map((item) => TaskAttention.fromJson(item.cast<String, dynamic>()))
      .where((item) => item.sessionId > 0)
      .toList();
}
