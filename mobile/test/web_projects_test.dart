import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_secure_storage/flutter_secure_storage.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/l10n/l10n.dart';
import 'package:hoxi/core/navigation/navigation_guard.dart';
import 'package:hoxi/features/web_projects/data/web_projects_repository.dart';
import 'package:hoxi/features/web_projects/models/web_project.dart';
import 'package:hoxi/features/web_projects/presentation/web_projects_panel.dart';
import 'package:mobile_scanner/mobile_scanner.dart';

// ignore: depend_on_referenced_packages
import 'package:url_launcher_platform_interface/url_launcher_platform_interface.dart';

void main() {
  setUp(() {
    AppNavigationGuard.resetForTesting();
    FlutterSecureStorage.setMockInitialValues({});
  });

  test(
    'accepts complete HTTPS websites and rejects pairing and deceptive links',
    () {
      for (final link in [
        'https://antigravity.google.com/',
        ' HTTPS://example.org:8443/dashboard ',
        'https://[fd00::1]:8443/',
        'https://example.org/r/instance?p=c%2Fsession',
        'https://example.org/dashboard?code=example&token=example',
      ]) {
        expect(parseWebsiteLink(link), isNotNull, reason: link);
      }
      for (final link in [
        'https://',
        'https:///example.org',
        '//example.org',
        'http://example.org',
        'javascript:alert(1)',
        'intent://example.org',
        'hoxi://pair',
        'https://example.org@evil.example/',
        'https://@example.org/',
        r'https://example.org\@evil.example/',
        'https://example.org:65536/',
        'https://example.org:9999999999999999999999999999/',
        'https://example.org/?q=%FF',
        'https://example.org/?type=hoxi&token=synthetic',
        'https://example.org/?mobilePairing=synthetic',
        'https://example.org/mobile/auth?code=synthetic',
        'https://example.org/mobile/auth/?code=synthetic',
        'https://example.org/custom?code=synthetic&relayUrl=%2Fapi%2Ftunnel%2Fgopanel-nodes%2F42',
        'https://example.org/?e2eeKey=synthetic',
        '{"type":"hoxi","url":"https://example.org"}',
        'https://example.org/${'例' * 1000}',
      ]) {
        expect(parseWebsiteLink(link), isNull, reason: link);
      }
    },
  );

  test('keeps query and fragment links out of saved projects', () {
    for (final link in [
      'https://example.org/?ticket=synthetic',
      'https://example.org/#ticket=synthetic',
      'https://example.org/?',
    ]) {
      expect(isBookmarkableWebsiteLink(parseWebsiteLink(link)!), isFalse);
      expect(() => WebProject.create('', link), throwsFormatException);
    }
    expect(WebProject.create('', 'https://example.org/').name, 'example.org');
    expect(
      WebProject.create('😀' * 80, 'https://example.org/').name,
      '😀' * 80,
    );
    final longHost = '${'a' * 40}.${'b' * 40}.example.org';
    expect(longHost.length, greaterThan(80));
    expect(
      () => WebProject.create('', 'https://$longHost/'),
      throwsFormatException,
    );
    final namedLongHost = WebProject.create('Long Host', 'https://$longHost/');
    expect(namedLongHost.name, 'Long Host');
    expect(WebProject.fromJson(namedLongHost.toJson()).name, 'Long Host');
  });

  test(
    'explicitly named long-host web project survives repository save and reload',
    () async {
      final repo = WebProjectsRepository();
      final longHost = '${'a' * 40}.${'b' * 40}.example.org';
      final project = WebProject.create('Portal', 'https://$longHost/app');
      final saved = await repo.save(project);
      expect(saved.single.name, 'Portal');
      final reloaded = await WebProjectsRepository().list();
      expect(reloaded.single.name, 'Portal');
      expect(reloaded.single.uri.host, longHost);
    },
  );

  test(
    'serializes writes, restores projects, and guards stale mutations',
    () async {
      final repo = WebProjectsRepository();
      final first = WebProject.create(
        'Antigravity',
        'https://antigravity.google.com/',
      );
      final second = WebProject.create('Team', 'https://dashboard.example/');
      await Future.wait([repo.save(first), repo.save(second)]);
      final restored = WebProjectsRepository();
      expect((await restored.list()).map((project) => project.name), [
        'Team',
        'Antigravity',
      ]);
      await expectLater(repo.save(first), throwsA(WebProjectFailure.duplicate));
      await expectLater(
        repo.save(second, replacing: first),
        throwsA(WebProjectFailure.duplicate),
      );

      final renamed = WebProject.create('Remote', first.uri.toString());
      await repo.save(renamed, replacing: first);
      await expectLater(repo.remove(first), throwsA(WebProjectFailure.changed));
      await repo.remove(renamed);
      expect((await restored.list()).single.name, 'Team');
    },
  );

  test(
    'keeps valid bookmarks accessible without erasing unreadable records',
    () async {
      const key = 'hoxi.web_projects.v1';
      const storage = FlutterSecureStorage();
      final first = WebProject.create('One', 'https://example.org/');
      final second = WebProject.create('Two', 'https://example.org/second');
      final unreadable = {'different_schema': 2};
      await storage.write(key: key, value: jsonEncode([first, unreadable]));
      final repo = WebProjectsRepository(storage: storage);
      expect((await repo.list()).single.name, 'One');
      await repo.save(second);
      final saved =
          jsonDecode((await storage.read(key: key))!) as List<dynamic>;
      expect(saved, [second.toJson(), first.toJson(), unreadable]);
    },
  );

  testWidgets('adds, opens externally, edits, and removes a web project', (
    tester,
  ) async {
    final launcher = _mockLauncher();
    await _showProjects(tester);
    await _tapText(tester, 'Add web project');
    await _tapText(tester, 'Save');
    expect(
      find.text('Use a complete HTTPS link, not a device pairing code'),
      findsOneWidget,
    );
    await tester.enterText(
      find.byType(TextField).at(0),
      'https://antigravity.google.com/',
    );
    await tester.pumpAndSettle();
    await tester.enterText(find.byType(TextField).at(1), 'Antigravity');
    await tester.pump();
    await _tapText(tester, 'Save');
    expect(find.byType(TextField), findsNothing);
    expect((await WebProjectsRepository().list()).single.name, 'Antigravity');
    await _tapText(tester, 'Antigravity');
    expect(launcher.opened, ['https://antigravity.google.com/']);
    expect(launcher.modes.single, PreferredLaunchMode.externalApplication);

    final projectMenu = find.byWidgetPredicate(
      (widget) => widget is PopupMenuButton,
    );
    await tester.tap(projectMenu);
    await tester.pumpAndSettle();
    await _tapText(tester, 'Edit web project');
    await tester.enterText(find.byType(TextField).at(1), 'Remote');
    await _tapText(tester, 'Save');
    expect(find.text('Remote'), findsOneWidget);

    await tester.tap(projectMenu);
    await tester.pumpAndSettle();
    await _tapText(tester, 'Remove web project');
    await _tapText(tester, 'Cancel');
    expect(find.text('Remote'), findsOneWidget);
    await tester.tap(projectMenu);
    await tester.pumpAndSettle();
    await _tapText(tester, 'Remove web project');
    await _tapText(tester, 'Remove web project', button: true);
    expect(find.text('No web projects yet'), findsOneWidget);
    expect(await WebProjectsRepository().list(), isEmpty);
  });

  testWidgets(
    'scanner ignores pairings and never opens or saves without a tap',
    (tester) async {
      final launcher = _mockLauncher();
      const camera = MethodChannel(
        'dev.steenbakker.mobile_scanner/scanner/method',
      );
      final messenger = tester.binding.defaultBinaryMessenger;
      messenger.setMockMethodCallHandler(camera, (_) async => null);
      addTearDown(() => messenger.setMockMethodCallHandler(camera, null));

      await _showProjects(tester);
      await _tapText(tester, 'Add web project');
      await tester.tap(find.byTooltip('Scan website QR code'));
      await tester.pumpAndSettle();

      final scannerFinder = find.byType(MobileScanner);
      void scan(String link) =>
          tester.widget<MobileScanner>(scannerFinder).onDetect!(
            BarcodeCapture(
              barcodes: [Barcode(format: BarcodeFormat.qrCode, rawValue: link)],
            ),
          );
      scan('{"type":"hoxi","url":"https://example.org"}');
      await tester.pump();
      expect(find.byType(MobileScanner), findsOneWidget);
      expect(launcher.opened, isEmpty);

      const link = 'https://example.org/session?ticket=synthetic';
      final navigator = Navigator.of(tester.element(scannerFinder));
      navigator.didStartUserGesture();
      scan(link);
      navigator.didStopUserGesture();
      expect(scannerFinder, findsOneWidget);
      await tester.tap(find.byType(BackButton));
      await tester.pumpAndSettle();
      expect(find.text('https://example.org'), findsNothing);
      await tester.pump(const Duration(milliseconds: 550));
      await tester.tap(find.byTooltip('Scan website QR code'));
      await tester.pumpAndSettle();
      scan(link);
      scan(link);
      await tester.pumpAndSettle();
      expect(find.text('https://example.org'), findsOneWidget);
      expect(launcher.opened, isEmpty);
      expect(
        tester
            .widget<FilledButton>(
              find.ancestor(
                of: find.text('Save'),
                matching: find.byType(FilledButton),
              ),
            )
            .onPressed,
        isNull,
      );

      await _tapText(tester, 'Open without saving');
      expect(launcher.opened, [link]);
      expect(await WebProjectsRepository().list(), isEmpty);
    },
  );
}

Future<void> _showProjects(WidgetTester tester) async {
  await tester.pumpWidget(
    const ProviderScope(
      child: MaterialApp(
        locale: Locale('en'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(body: WebProjectsPanel()),
      ),
    ),
  );
  await tester.pumpAndSettle();
}

Future<void> _tapText(
  WidgetTester tester,
  String label, {
  bool button = false,
}) async {
  final text = find.text(label);
  await tester.tap(
    button
        ? find.ancestor(of: text, matching: find.byType(FilledButton))
        : text,
  );
  await tester.pumpAndSettle();
  await tester.pump(const Duration(milliseconds: 550));
}

_FakeLauncher _mockLauncher() {
  final previous = UrlLauncherPlatform.instance;
  final launcher = _FakeLauncher();
  UrlLauncherPlatform.instance = launcher;
  addTearDown(() => UrlLauncherPlatform.instance = previous);
  return launcher;
}

class _FakeLauncher extends UrlLauncherPlatform {
  final opened = <String>[];
  final modes = <PreferredLaunchMode>[];

  @override
  Never? get linkDelegate => null;

  @override
  Future<bool> launchUrl(String url, LaunchOptions options) async {
    opened.add(url);
    modes.add(options.mode);
    return true;
  }
}
