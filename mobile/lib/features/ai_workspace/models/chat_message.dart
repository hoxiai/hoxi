import 'package:flutter/foundation.dart';

import 'code_tool_step_detail.dart';

class ChatMessage {
  final String id;
  final String hoxiMessageId;
  final String agentMode;
  final String text;
  final bool isUser; // true: 用户发送, false: AI 回复
  final DateTime timestamp;
  final String reasoning;
  final String activity;
  final bool isStreaming;
  final String agentLabel;
  final int durationMs;
  final int totalTokens;
  final List<String> toolSteps;
  final List<CodeToolStepDetail> toolDetails;
  final String? imageDataUrl;
  final List<String> imageDataUrls;

  List<String> get allImageDataUrls {
    final out = <String>[];
    final single = imageDataUrl?.trim() ?? '';
    if (single.isNotEmpty) out.add(single);
    for (final url in imageDataUrls) {
      final trimmed = url.trim();
      if (trimmed.isNotEmpty && !out.contains(trimmed)) out.add(trimmed);
    }
    return out;
  }

  bool get hasImage => allImageDataUrls.isNotEmpty;

  const ChatMessage({
    required this.id,
    this.hoxiMessageId = '',
    this.agentMode = '',
    required this.text,
    required this.isUser,
    required this.timestamp,
    this.reasoning = '',
    this.activity = '',
    this.isStreaming = false,
    this.agentLabel = '',
    this.durationMs = 0,
    this.totalTokens = 0,
    this.toolSteps = const [],
    this.toolDetails = const [],
    this.imageDataUrl,
    this.imageDataUrls = const [],
  });

  ChatMessage copyWith({
    String? id,
    String? hoxiMessageId,
    String? agentMode,
    String? text,
    bool? isUser,
    DateTime? timestamp,
    String? reasoning,
    String? activity,
    bool? isStreaming,
    String? agentLabel,
    int? durationMs,
    int? totalTokens,
    List<String>? toolSteps,
    List<CodeToolStepDetail>? toolDetails,
    String? imageDataUrl,
    List<String>? imageDataUrls,
  }) {
    return ChatMessage(
      id: id ?? this.id,
      hoxiMessageId: hoxiMessageId ?? this.hoxiMessageId,
      agentMode: agentMode ?? this.agentMode,
      text: text ?? this.text,
      isUser: isUser ?? this.isUser,
      timestamp: timestamp ?? this.timestamp,
      reasoning: reasoning ?? this.reasoning,
      activity: activity ?? this.activity,
      isStreaming: isStreaming ?? this.isStreaming,
      agentLabel: agentLabel ?? this.agentLabel,
      durationMs: durationMs ?? this.durationMs,
      totalTokens: totalTokens ?? this.totalTokens,
      toolSteps: toolSteps ?? this.toolSteps,
      toolDetails: toolDetails ?? this.toolDetails,
      imageDataUrl: imageDataUrl ?? this.imageDataUrl,
      imageDataUrls: imageDataUrls ?? this.imageDataUrls,
    );
  }

  factory ChatMessage.fromAiMessageJson(Map<String, dynamic> json) {
    final role = (json['role'] ?? '').toString().toLowerCase();
    final rawSteps = json['toolSteps'];
    final rawImages = json['imageDataUrls'];
    return ChatMessage(
      id: (json['id'] ?? '').toString(),
      hoxiMessageId: (json['hoxiMessageId'] ?? '').toString(),
      agentMode: (json['agentMode'] ?? '').toString(),
      text: (json['content'] ?? '').toString(),
      isUser: role == 'user',
      timestamp:
          DateTime.tryParse((json['createdAt'] ?? '').toString()) ??
          DateTime.now(),
      reasoning: (json['reasoning'] ?? '').toString(),
      durationMs: (json['durationMs'] as num?)?.toInt() ?? 0,
      totalTokens: (json['totalTokens'] as num?)?.toInt() ?? 0,
      toolSteps: rawSteps is List
          ? rawSteps
                .map((e) => e.toString().trim())
                .where((e) => e.isNotEmpty)
                .toList(growable: false)
          : const [],
      imageDataUrl: json['imageDataUrl']?.toString(),
      imageDataUrls: rawImages is List
          ? rawImages
                .map((e) => e.toString().trim())
                .where((e) => e.isNotEmpty)
                .toList(growable: false)
          : const [],
    );
  }

  @override
  bool operator ==(Object other) {
    if (identical(this, other)) return true;
    return other is ChatMessage &&
        other.id == id &&
        other.hoxiMessageId == hoxiMessageId &&
        other.agentMode == agentMode &&
        other.text == text &&
        other.isUser == isUser &&
        other.timestamp == timestamp &&
        other.reasoning == reasoning &&
        other.activity == activity &&
        other.isStreaming == isStreaming &&
        other.agentLabel == agentLabel &&
        other.durationMs == durationMs &&
        other.totalTokens == totalTokens &&
        listEquals(other.toolSteps, toolSteps) &&
        listEquals(other.toolDetails, toolDetails) &&
        other.imageDataUrl == imageDataUrl &&
        listEquals(other.imageDataUrls, imageDataUrls);
  }

  @override
  int get hashCode => Object.hash(
    id,
    hoxiMessageId,
    agentMode,
    text,
    isUser,
    timestamp,
    reasoning,
    activity,
    isStreaming,
    agentLabel,
    durationMs,
    totalTokens,
    Object.hashAll(toolSteps),
    Object.hashAll(toolDetails),
    imageDataUrl,
    Object.hashAll(imageDataUrls),
  );
}
