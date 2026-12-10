import 'package:flutter/widgets.dart';

import '../../../core/models/gopanel_mobile_pairing_link.dart';

final _unsafeLinkCharacters = RegExp(
  r'[\u0000-\u0020\u007f-\u009f\u202a-\u202e\u2066-\u2069\\]',
);
final _websiteHost = RegExp(r'^[a-z0-9.-]+$');
final _authorityEnd = RegExp(r'[/#?]');
final _trimPathEnd = RegExp(r'/+$');

/// Website QR codes are browser links, never Hoxi node authorizations.
Uri? parseWebsiteLink(String raw) {
  final link = raw.trim();
  if (link.length > 4096 ||
      !link.toLowerCase().startsWith('https://') ||
      _unsafeLinkCharacters.hasMatch(link)) {
    return null;
  }
  final authorityEnd = link.indexOf(_authorityEnd, 'https://'.length);
  final authority = link.substring(
    'https://'.length,
    authorityEnd < 0 ? link.length : authorityEnd,
  );
  if (authority.isEmpty || authority.contains('@')) return null;
  try {
    final uri = Uri.parse(link);
    if (uri.host.isEmpty ||
        uri.toString().length > 4096 ||
        (uri.hasPort && (uri.port <= 0 || uri.port > 65535)) ||
        (!_websiteHost.hasMatch(uri.host) && !uri.host.contains(':'))) {
      return null;
    }
    return _isPairingLink(uri) ? null : uri;
  } on FormatException {
    return null;
  }
}

bool _isPairingLink(Uri uri) {
  if (isGopanelMobilePairingLink(uri.path, uri.queryParameters)) return true;
  final path = uri.path.replaceFirst(_trimPathEnd, '');
  return uri.queryParametersAll.entries.any(
    (param) => switch (param.key.toLowerCase()) {
      'mobilepairing' || 'relaytoken' || 'tunneltoken' || 'e2eekey' => true,
      'type' => param.value.any(
        (type) => const [
          'hoxi',
          'gopanel',
          'gopanel-relay',
        ].contains(type.trim().toLowerCase()),
      ),
      'code' => path.endsWith('/mobile/auth') || path.endsWith('/mobile'),
      _ => false,
    },
  );
}

// Treat parameters and fragments as potentially short-lived or sensitive.
// Never silently strip them: doing so can open a different page.
bool isBookmarkableWebsiteLink(Uri uri) => !uri.hasQuery && !uri.hasFragment;

class WebProject {
  const WebProject._(this.name, this.uri);

  factory WebProject.create(String name, String link) {
    final uri = parseWebsiteLink(link);
    final label = name.trim();
    if (uri == null || !isBookmarkableWebsiteLink(uri)) {
      throw const FormatException('Invalid website project');
    }
    final displayName = label.isEmpty ? uri.host : label;
    if (displayName.isEmpty || displayName.characters.length > 80) {
      throw const FormatException('Invalid website project');
    }
    return WebProject._(displayName, uri);
  }

  factory WebProject.fromJson(Object? json) {
    if (json case {'name': final String name, 'url': final String url}) {
      return WebProject.create(name, url);
    }
    throw const FormatException('Invalid website project record');
  }

  final String name;
  final Uri uri;

  Map<String, String> toJson() => {'name': name, 'url': uri.toString()};
}
