import 'dart:convert';

import 'package:flutter/foundation.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';

import '../../../core/storage/connection_list_signal.dart';
import '../../../core/storage/storage_address_cookie_helpers.dart';
import '../models/web_project.dart';

enum WebProjectFailure implements Exception { duplicate, changed }

/// Independent of the active Hoxi/GoPanel node. Stores names and links only.
class WebProjectsRepository {
  WebProjectsRepository({FlutterSecureStorage? storage})
    : _storage =
          storage ??
          FlutterSecureStorage(
            mOptions: buildMacOsSecureStorageOptions(releaseMode: kReleaseMode),
          );

  static const _key = 'hoxi.web_projects.v1';
  final FlutterSecureStorage _storage;
  final _writes = SerializedWriteQueue();

  Future<List<WebProject>> list() => _writes.run(() async {
    final (projects, _) = await _read();
    return List.unmodifiable(projects);
  });

  Future<(List<WebProject>, List<dynamic>)> _read() async {
    final raw = await _storage.read(key: _key);
    final projects = <WebProject>[];
    final unreadable = <dynamic>[];
    if (raw == null) return (projects, unreadable);
    for (final item in jsonDecode(raw) as List<dynamic>) {
      try {
        projects.add(WebProject.fromJson(item));
      } on FormatException {
        // A single bad or forward-version record must not hide the rest or be erased on write.
        unreadable.add(item);
      }
    }
    return (projects, unreadable);
  }

  Future<List<WebProject>> save(WebProject project, {WebProject? replacing}) =>
      _update((items) {
        final index = replacing == null ? -1 : _indexOf(items, replacing);
        if (replacing != null && index < 0) throw WebProjectFailure.changed;
        if (items.any((item) => item.uri == project.uri) &&
            (index < 0 || items[index].uri != project.uri)) {
          throw WebProjectFailure.duplicate;
        }
        if (index < 0) {
          items.insert(0, project);
        } else {
          items[index] = project;
        }
      });

  Future<List<WebProject>> remove(WebProject project) => _update((items) {
    final index = _indexOf(items, project);
    if (index < 0) throw WebProjectFailure.changed;
    items.removeAt(index);
  });

  int _indexOf(List<WebProject> items, WebProject project) => items.indexWhere(
    (item) => item.uri == project.uri && item.name == project.name,
  );

  Future<List<WebProject>> _update(void Function(List<WebProject>) mutate) =>
      _writes.run(() async {
        final (items, unreadable) = await _read();
        mutate(items);
        await _storage.write(
          key: _key,
          value: jsonEncode([...items, ...unreadable]),
        );
        return List.unmodifiable(items);
      });
}
