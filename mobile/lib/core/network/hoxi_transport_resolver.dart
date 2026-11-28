import 'dart:async';

import 'package:flutter/foundation.dart' show listEquals;

import '../storage/node_transport.dart';

/// Chooses which transport to use for a Hoxi node.
///
/// Transports are probed in preference order (LAN first, then relays) with a
/// short timeout, and the first reachable one wins. LAN candidates are probed
/// concurrently so multiple unreachable virtual/secondary interfaces do not
/// multiply the wait before falling back to a relay. The winner is cached for
/// [cacheTtl] so a known-good transport is reused without re-probing; pass
/// [force] (or call [invalidate]) to re-probe after a failure or a network
/// change.
class HoxiTransportResolver {
  HoxiTransportResolver({
    this.lanTimeout = const Duration(seconds: 2),
    this.relayTimeout = const Duration(seconds: 6),
    this.cacheTtl = const Duration(minutes: 5),
  });

  final Duration lanTimeout;
  final Duration relayTimeout;
  final Duration cacheTtl;

  String? _cachedUrl;
  DateTime? _cachedAt;
  List<String> _cachedSignature = const [];

  /// Returns the first reachable url among [transports], or null when none is
  /// reachable. [probe] reports whether a url answers.
  Future<String?> resolve(
    List<NodeTransport> transports, {
    required Future<bool> Function(String url) probe,
    bool force = false,
  }) async {
    final ordered = NodeTransport.ordered(transports);
    if (ordered.isEmpty) return null;
    final signature = ordered.map((t) => t.url).toList();
    if (!force && _cacheValid(signature)) {
      return _cachedUrl;
    }
    final lanGroup = [
      for (final t in ordered)
        if (!t.isRelay) t,
    ];
    final relayGroup = [
      for (final t in ordered)
        if (t.isRelay) t,
    ];

    if (lanGroup.isNotEmpty) {
      final lanWinner = await _probeFirstReachable(
        lanGroup,
        probe: probe,
        timeout: lanTimeout,
      );
      if (lanWinner != null) {
        _remember(lanWinner, signature);
        return lanWinner;
      }
    }
    for (final transport in relayGroup) {
      try {
        if (await probe(transport.url).timeout(relayTimeout)) {
          _remember(transport.url, signature);
          return transport.url;
        }
      } catch (_) {
        // Probe failed or timed out; try the next transport.
      }
    }
    _clearCache();
    return null;
  }

  Future<String?> _probeFirstReachable(
    List<NodeTransport> candidates, {
    required Future<bool> Function(String url) probe,
    required Duration timeout,
  }) async {
    if (candidates.length == 1) {
      try {
        if (await probe(candidates.first.url).timeout(timeout)) {
          return candidates.first.url;
        }
      } catch (_) {
        // Probe failed or timed out.
      }
      return null;
    }
    final completer = Completer<String?>();
    final results = List<bool?>.filled(candidates.length, null);
    var remaining = candidates.length;

    void trySettle() {
      if (completer.isCompleted) return;
      for (var i = 0; i < results.length; i++) {
        final r = results[i];
        if (r == null) break;
        if (r) {
          completer.complete(candidates[i].url);
          return;
        }
      }
      if (remaining == 0) {
        completer.complete(null);
      }
    }

    for (var i = 0; i < candidates.length; i++) {
      final idx = i;
      final url = candidates[i].url;
      unawaited(
        probe(url)
            .timeout(timeout)
            .then((ok) {
              results[idx] = ok;
              remaining--;
              trySettle();
            })
            .catchError((Object _) {
              results[idx] = false;
              remaining--;
              trySettle();
            }),
      );
    }
    return completer.future;
  }

  /// Drops the cached transport so the next [resolve] re-probes.
  void invalidate() => _clearCache();

  bool _cacheValid(List<String> signature) {
    if (_cachedUrl == null || _cachedAt == null) return false;
    if (DateTime.now().difference(_cachedAt!) > cacheTtl) return false;
    return listEquals(signature, _cachedSignature);
  }

  void _remember(String url, List<String> signature) {
    _cachedUrl = url;
    _cachedAt = DateTime.now();
    _cachedSignature = signature;
  }

  void _clearCache() {
    _cachedUrl = null;
    _cachedAt = null;
    _cachedSignature = const [];
  }
}
