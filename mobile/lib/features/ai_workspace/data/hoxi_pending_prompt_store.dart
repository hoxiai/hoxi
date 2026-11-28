import 'dart:convert';

import 'package:shared_preferences/shared_preferences.dart';

import '../models/hoxi_pending_prompt_record.dart';

/// Bounded persistent store of interrupted Hoxi `prompt_async` request IDs.
///
/// Mirrors desktop `web/src/store/pending-request-recovery.ts`: stores only
/// `{nodeKey, sessionId, hoxiSessionId, directory, clientRequestId, createdAtMs,
/// status, lastError}` — never prompt content or attachments — with a 24h TTL
/// and a hard cap of 20 records.
class HoxiPendingPromptStore {
  static const String prefKey = 'hoxi.pending_prompts_v1';
  static const int maxRecords = 20;
  static const Duration ttl = Duration(hours: 24);

  const HoxiPendingPromptStore._();

  static String _entryKey(String nodeKey, int sessionId) =>
      '${nodeKey.trim()}::$sessionId';

  static Future<List<HoxiPendingPromptRecord>> loadAll({
    DateTime? now,
  }) async {
    try {
      final prefs = await SharedPreferences.getInstance();
      final raw = prefs.getString(prefKey);
      if (raw == null || raw.trim().isEmpty) return const [];
      final decoded = jsonDecode(raw);
      if (decoded is! List) return const [];
      final cutoffMs = (now ?? DateTime.now()).subtract(ttl).millisecondsSinceEpoch;
      final out = <HoxiPendingPromptRecord>[];
      for (final item in decoded.whereType<Map>()) {
        final rec = HoxiPendingPromptRecord.fromJson(
          item.cast<String, dynamic>(),
        );
        if (rec.clientRequestId.isEmpty ||
            rec.sessionId <= 0 ||
            rec.hoxiSessionId.isEmpty) {
          continue;
        }
        if (rec.createdAtMs > 0 && rec.createdAtMs < cutoffMs) continue;
        out.add(rec);
      }
      return out;
    } catch (_) {
      return const [];
    }
  }

  static Future<HoxiPendingPromptRecord?> getForSession({
    required String nodeKey,
    required int sessionId,
    DateTime? now,
  }) async {
    final all = await loadAll(now: now);
    final key = _entryKey(nodeKey, sessionId);
    for (final rec in all) {
      if (_entryKey(rec.nodeKey, rec.sessionId) == key) return rec;
    }
    return null;
  }

  static Future<void> save(
    HoxiPendingPromptRecord record, {
    DateTime? now,
  }) async {
    if (record.clientRequestId.trim().isEmpty ||
        record.sessionId <= 0 ||
        record.hoxiSessionId.trim().isEmpty) {
      return;
    }
    final existing = await loadAll(now: now);
    final key = _entryKey(record.nodeKey, record.sessionId);
    final next = <HoxiPendingPromptRecord>[
      for (final item in existing)
        if (_entryKey(item.nodeKey, item.sessionId) != key) item,
      record,
    ];
    while (next.length > maxRecords) {
      next.removeAt(0);
    }
    await _persist(next);
  }

  static Future<void> remove({
    required String nodeKey,
    required int sessionId,
  }) async {
    final existing = await loadAll();
    final key = _entryKey(nodeKey, sessionId);
    final next = existing
        .where((item) => _entryKey(item.nodeKey, item.sessionId) != key)
        .toList();
    await _persist(next);
  }

  static Future<void> _persist(List<HoxiPendingPromptRecord> items) async {
    try {
      final prefs = await SharedPreferences.getInstance();
      if (items.isEmpty) {
        await prefs.remove(prefKey);
      } else {
        await prefs.setString(
          prefKey,
          jsonEncode(items.map((e) => e.toJson()).toList()),
        );
      }
    } catch (_) {}
  }
}
