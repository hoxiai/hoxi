import 'dart:convert';

import 'package:dio/dio.dart';

import '../../../core/network/api_client.dart';

/// Authenticated image resolution & bounded LRU cache for both turn attachments
/// (user & assistant `file`/`tool` parts) and Markdown `![alt](src)` images.
///
/// Always routes workspace-relative and `/api/hoxi/*` image reads through
/// [ApiClient] so LAN pairing tokens, GoPanel JWT headers, and `hoxi-e2ee-v1`
/// decryption are preserved transparently.
class HoxiTurnMediaHelper {
  static const int _maxCacheEntries = 48;
  static const int _maxImageBytes = 8 * 1024 * 1024;
  static final RegExp _rasterExtRe = RegExp(
    r'\.(png|jpe?g|webp|gif|bmp|heic|heif|avif)$',
    caseSensitive: false,
  );

  final ApiClient _apiClient;
  final Map<String, String> _cache = <String, String>{};

  HoxiTurnMediaHelper(this._apiClient);

  void _remember(String key, String dataUrl) {
    if (key.isEmpty || dataUrl.isEmpty) return;
    _cache.remove(key);
    while (_cache.length >= _maxCacheEntries) {
      _cache.remove(_cache.keys.first);
    }
    _cache[key] = dataUrl;
  }

  static bool isSafeRasterDataUrl(String raw) {
    final lower = raw.trim().toLowerCase();
    if (!lower.startsWith('data:image/')) return false;
    return !lower.startsWith('data:image/svg');
  }

  static bool isHttpUrl(String raw) {
    final uri = Uri.tryParse(raw.trim());
    return uri != null && (uri.scheme == 'http' || uri.scheme == 'https');
  }

  static bool isUnsafePathOrScheme(String raw) {
    final trimmed = raw.trim();
    if (trimmed.isEmpty) return true;
    final lower = trimmed.toLowerCase();
    if (lower.startsWith('javascript:') ||
        lower.startsWith('file:') ||
        lower.startsWith('blob:') ||
        lower.startsWith('data:image/svg') ||
        lower.startsWith('vbscript:')) {
      return true;
    }
    if (trimmed.contains('\x00')) return true;
    final segments = trimmed.replaceAll(r'\', '/').split('/');
    if (segments.any((s) => s == '..')) return true;
    return false;
  }

  static String inferMimeFromPath(String path, {String fallback = 'image/png'}) {
    final clean = path.split('?').first.trim().toLowerCase();
    if (clean.endsWith('.jpg') || clean.endsWith('.jpeg')) return 'image/jpeg';
    if (clean.endsWith('.webp')) return 'image/webp';
    if (clean.endsWith('.gif')) return 'image/gif';
    if (clean.endsWith('.bmp')) return 'image/bmp';
    if (clean.endsWith('.avif')) return 'image/avif';
    if (clean.endsWith('.png')) return 'image/png';
    return fallback;
  }

  /// Resolves an image source found in Markdown (`![alt](src)`) or tool metadata.
  ///
  /// Returns either a `data:image/...` string (for local/authenticated node assets)
  /// or an `http(s)://` URL (for external web images), or `null` when invalid or
  /// unavailable.
  Future<String?> resolveImageSource(
    String rawSrc, {
    required String directory,
    String sessionId = '',
    String mimeHint = '',
  }) async {
    final trimmed = rawSrc.trim();
    if (trimmed.isEmpty) return null;
    if (isSafeRasterDataUrl(trimmed)) return trimmed;
    if (isHttpUrl(trimmed)) return trimmed;
    if (isUnsafePathOrScheme(trimmed)) return null;

    final cacheKey = '$directory|$sessionId|$trimmed';
    final cached = _cache[cacheKey];
    if (cached != null) return cached;

    // 1. Hoxi attachment content path (`/api/hoxi/attachments/att_.../content`)
    final attMatch = RegExp(
      r'^/api/hoxi/attachments/(att_[A-Za-z0-9_]+)(?:/content)?(?:\?.*)?$',
    ).firstMatch(trimmed);
    if (attMatch != null) {
      final path = '/api/hoxi/attachments/${attMatch.group(1)}/content';
      final dataUrl = await _fetchBytesAsDataUrl(
        path,
        mime: mimeHint.startsWith('image/') ? mimeHint : 'image/png',
      );
      if (dataUrl != null) _remember(cacheKey, dataUrl);
      return dataUrl;
    }

    // 2. `/api/hoxi/file/content?path=...` or `/file/content?path=...`
    if (trimmed.startsWith('/api/hoxi/file/content') ||
        trimmed.startsWith('/api/file/content') ||
        trimmed.startsWith('/file/content')) {
      final uri = Uri.tryParse(trimmed);
      final targetPath = uri?.queryParameters['path']?.trim() ?? '';
      if (targetPath.isEmpty || isUnsafePathOrScheme(targetPath)) return null;
      return _fetchWorkspaceImage(
        targetPath,
        directory: directory,
        sessionId: sessionId,
        mimeHint: mimeHint,
        cacheKey: cacheKey,
      );
    }

    // Reject arbitrary root-relative API paths that aren't workspace files.
    if (trimmed.startsWith('/api/')) return null;

    // 3. Workspace-relative image path (e.g. `charts/out.png` or `./plot.webp`)
    final normalizedPath = trimmed.replaceFirst(RegExp(r'^\./+'), '');
    if (normalizedPath.isEmpty || normalizedPath.startsWith('/')) {
      // Allow absolute path only if it has a raster extension and sits inside
      // what the server authorizes (server enforces tunnelFilePathAllowed).
      if (!_rasterExtRe.hasMatch(normalizedPath)) return null;
    }
    return _fetchWorkspaceImage(
      normalizedPath,
      directory: directory,
      sessionId: sessionId,
      mimeHint: mimeHint,
      cacheKey: cacheKey,
    );
  }

  /// Extracts image data URLs from tool call metadata (e.g. `hoxi_image`).
  Future<List<String>> resolveToolMetadataImages(
    Map<String, dynamic> state, {
    required String directory,
    String sessionId = '',
    int maxCount = 6,
  }) async {
    final meta = state['metadata'];
    if (meta is! Map) return const [];
    final m = meta.cast<String, dynamic>();
    final candidates = <({String src, String mime})>[];

    void addCandidate(Object? rawSrc, {String mime = ''}) {
      if (rawSrc is! String) return;
      final s = rawSrc.trim();
      if (s.isEmpty) return;
      final mLower = mime.trim().toLowerCase();
      final looksImage = mLower.startsWith('image/') ||
          s.startsWith('data:image/') ||
          s.startsWith('/api/hoxi/attachments/') ||
          _rasterExtRe.hasMatch(s.split('?').first);
      if (!looksImage) return;
      candidates.add((src: s, mime: mLower));
    }

    void inspectEntry(Object? item) {
      if (item is String) {
        addCandidate(item);
      } else if (item is Map) {
        final map = item.cast<String, dynamic>();
        final mime = (map['mime'] ?? map['mimeType'] ?? '').toString();
        final attId = (map['attachmentId'] ?? map['id'] ?? '').toString().trim();
        if (attId.startsWith('att_')) {
          addCandidate('/api/hoxi/attachments/$attId/content', mime: mime);
        } else {
          addCandidate(
            map['url'] ?? map['src'] ?? map['path'] ?? map['filePath'] ?? map['outputPath'],
            mime: mime,
          );
        }
      }
    }

    for (final listKey in const ['images', 'attachments', 'files']) {
      final rawList = m[listKey];
      if (rawList is List) {
        for (final item in rawList) {
          inspectEntry(item);
        }
      }
    }
    if (m['image'] != null) inspectEntry(m['image']);
    if (m['outputPath'] != null) addCandidate(m['outputPath']);
    if (m['url'] != null) {
      addCandidate(m['url'], mime: (m['mime'] ?? m['mimeType'] ?? '').toString());
    }

    final resolved = <String>[];
    for (final c in candidates) {
      if (resolved.length >= maxCount) break;
      final url = await resolveImageSource(
        c.src,
        directory: directory,
        sessionId: sessionId,
        mimeHint: c.mime,
      );
      if (url != null && url.isNotEmpty && !resolved.contains(url)) {
        resolved.add(url);
      }
    }
    return resolved;
  }

  Future<String?> _fetchWorkspaceImage(
    String targetPath, {
    required String directory,
    required String sessionId,
    required String mimeHint,
    required String cacheKey,
  }) async {
    final mime = mimeHint.startsWith('image/')
        ? mimeHint
        : inferMimeFromPath(targetPath);
    final dataUrl = await _fetchBytesAsDataUrl(
      '/api/hoxi/file/content',
      queryParameters: {
        'path': targetPath,
        if (directory.trim().isNotEmpty) 'directory': directory.trim(),
        if (sessionId.trim().isNotEmpty) 'sessionID': sessionId.trim(),
        'raw': '1',
      },
      mime: mime,
    );
    if (dataUrl != null) _remember(cacheKey, dataUrl);
    return dataUrl;
  }

  static String? _sniffRasterMime(List<int> bytes) {
    if (bytes.length >= 8 &&
        bytes[0] == 0x89 &&
        bytes[1] == 0x50 &&
        bytes[2] == 0x4E &&
        bytes[3] == 0x47) {
      return 'image/png';
    }
    if (bytes.length >= 3 &&
        bytes[0] == 0xFF &&
        bytes[1] == 0xD8 &&
        bytes[2] == 0xFF) {
      return 'image/jpeg';
    }
    if (bytes.length >= 6 &&
        bytes[0] == 0x47 &&
        bytes[1] == 0x49 &&
        bytes[2] == 0x46 &&
        bytes[3] == 0x38) {
      return 'image/gif';
    }
    if (bytes.length >= 12 &&
        bytes[0] == 0x52 &&
        bytes[1] == 0x49 &&
        bytes[2] == 0x46 &&
        bytes[3] == 0x46 &&
        bytes[8] == 0x57 &&
        bytes[9] == 0x45 &&
        bytes[10] == 0x42 &&
        bytes[11] == 0x50) {
      return 'image/webp';
    }
    return null;
  }

  Future<String?> _fetchBytesAsDataUrl(
    String path, {
    Map<String, dynamic>? queryParameters,
    required String mime,
  }) async {
    try {
      final res = await _apiClient.get<dynamic>(
        path,
        queryParameters: queryParameters,
        options: Options(
          responseType: ResponseType.bytes,
          receiveTimeout: const Duration(seconds: 20),
        ),
      );
      final raw = res.data;
      if (raw is List<int> && raw.isNotEmpty && raw.length <= _maxImageBytes) {
        final sniffed = _sniffRasterMime(raw);
        final effectiveMime = sniffed ?? mime;
        if (effectiveMime.toLowerCase().startsWith('image/svg')) return null;
        return 'data:$effectiveMime;base64,${base64Encode(raw)}';
      }
      if (raw is String && isSafeRasterDataUrl(raw)) {
        return raw.trim();
      }
      if (raw is Map) {
        final map = raw.cast<String, dynamic>();
        final enc = (map['encoding'] ?? '').toString().trim().toLowerCase();
        final content = (map['content'] ?? '').toString().trim();
        final respMime = (map['mimeType'] ?? map['mime'] ?? mime)
            .toString()
            .trim()
            .toLowerCase();
        if (enc == 'base64' &&
            content.isNotEmpty &&
            respMime.startsWith('image/') &&
            !respMime.startsWith('image/svg')) {
          return 'data:$respMime;base64,$content';
        }
      }
    } catch (_) {}
    return null;
  }
}
