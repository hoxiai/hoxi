String gopanelMobilePairingRelay(Map<String, String> query) =>
    (query['relay'] ?? query['relayUrl'] ?? query['tunnelUrl'] ?? '').trim();

bool isGopanelMobilePairingLink(String path, Map<String, String> query) {
  final normalizedPath = path.replaceAll(RegExp(r'^/+|/+$'), '');
  return query.containsKey('mobilePairing') ||
      (query.containsKey('code') &&
          (normalizedPath.endsWith('mobile/auth') ||
              normalizedPath == 'mobile' ||
              gopanelMobilePairingRelay(
                query,
              ).contains('/api/tunnel/gopanel-nodes/')));
}
