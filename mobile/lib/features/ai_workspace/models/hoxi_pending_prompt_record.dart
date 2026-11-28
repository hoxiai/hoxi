/// Metadata for an interrupted `prompt_async` request persisted across app
/// restarts so the client can reconcile admission status via
/// `GET /api/hoxi/requests/<clientRequestId>` without ever auto-replaying or
/// storing prompt text / attachments on disk.
class HoxiPendingPromptRecord {
  final String nodeKey;
  final int sessionId;
  final String hoxiSessionId;
  final String directory;
  final String clientRequestId;
  final int createdAtMs;
  final String status;
  final String lastError;

  const HoxiPendingPromptRecord({
    required this.nodeKey,
    required this.sessionId,
    required this.hoxiSessionId,
    required this.directory,
    required this.clientRequestId,
    required this.createdAtMs,
    this.status = 'outcome_unknown',
    this.lastError = '',
  });

  HoxiPendingPromptRecord copyWith({
    String? status,
    String? lastError,
  }) {
    return HoxiPendingPromptRecord(
      nodeKey: nodeKey,
      sessionId: sessionId,
      hoxiSessionId: hoxiSessionId,
      directory: directory,
      clientRequestId: clientRequestId,
      createdAtMs: createdAtMs,
      status: status ?? this.status,
      lastError: lastError ?? this.lastError,
    );
  }

  Map<String, dynamic> toJson() => {
    'nodeKey': nodeKey,
    'sessionId': sessionId,
    'hoxiSessionId': hoxiSessionId,
    'directory': directory,
    'clientRequestId': clientRequestId,
    'createdAtMs': createdAtMs,
    'status': status,
    'lastError': lastError,
  };

  factory HoxiPendingPromptRecord.fromJson(Map<String, dynamic> json) {
    return HoxiPendingPromptRecord(
      nodeKey: (json['nodeKey'] ?? '').toString().trim(),
      sessionId: (json['sessionId'] as num?)?.toInt() ?? 0,
      hoxiSessionId: (json['hoxiSessionId'] ?? '').toString().trim(),
      directory: (json['directory'] ?? '').toString().trim(),
      clientRequestId: (json['clientRequestId'] ?? '').toString().trim(),
      createdAtMs: (json['createdAtMs'] as num?)?.toInt() ?? 0,
      status: (json['status'] ?? 'outcome_unknown').toString().trim(),
      lastError: (json['lastError'] ?? '').toString().trim(),
    );
  }
}
