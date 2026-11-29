import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/l10n/l10n.dart';
import 'package:hoxi/core/theme/app_theme.dart';
import 'package:hoxi/features/ai_workspace/models/ai_dev_session.dart';
import 'package:hoxi/features/ai_workspace/presentation/screens/code_terminal_screen.dart';
import 'package:hoxi/shared/widgets/chat_image_preview.dart';

void main() {
  for (final theme in [AppTheme.lightTheme, AppTheme.darkTheme]) {
    testWidgets(
      'dark terminal header is readable in ${theme.brightness.name} mode',
      (tester) async {
        await tester.pumpWidget(
          _app(
            theme,
            (context) => Navigator.of(context).push<void>(
              MaterialPageRoute(
                builder: (_) => CodeTerminalScreen(
                  session: AiDevSession.fromJson({
                    'id': 1,
                    'title': 'Test session',
                  }),
                  terminalId: 1,
                  task: null,
                  projectName: 'Test project',
                  nativeProtocol: true,
                ),
              ),
            ),
          ),
        );
        await tester.tap(find.text('Open'));
        await tester.pumpAndSettle();

        final header = find.byType(AppBar);
        final l10n = tester.element(header).l10n;
        final back = find.byType(BackButton);
        for (final control in [
          find.text(l10n.codeWsTerminalTaskTitle(l10n.codeWsTerminalNoTask)),
          back,
          find.byIcon(Icons.timeline_rounded),
          find.byIcon(Icons.folder_outlined),
        ]) {
          final text = tester.widget<RichText>(
            find.descendant(of: control, matching: find.byType(RichText)),
          );
          expect(text.text.style!.color, Colors.white);
        }
        expect(
          _statusBarStyle(tester).statusBarIconBrightness,
          Brightness.light,
        );
        expect(_statusBarStyle(tester).statusBarBrightness, Brightness.dark);

        await tester.tap(back);
        await tester.pumpAndSettle();
        expect(find.byType(CodeTerminalScreen), findsNothing);
      },
    );
  }

  testWidgets('full-screen preview keeps the status bar and controls readable', (
    tester,
  ) async {
    tester.view.padding = FakeViewPadding(
      top: 24 * tester.view.devicePixelRatio,
    );
    addTearDown(tester.view.resetPadding);
    await tester.pumpWidget(
      _app(
        AppTheme.lightTheme,
        (context) => showChatImagePreview(
          context,
          imageDataUrl:
              'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=',
        ),
      ),
    );
    expect(_statusBarStyle(tester).statusBarIconBrightness, Brightness.dark);

    await tester.tap(find.text('Open'));
    await tester.pumpAndSettle();
    expect(_statusBarStyle(tester).statusBarIconBrightness, Brightness.light);
    expect(_statusBarStyle(tester).statusBarBrightness, Brightness.dark);
    final backdrop = find.byKey(const ValueKey('chat_image_preview_backdrop'));
    expect(tester.getTopLeft(backdrop).dy, 24);

    final close = find.byKey(const ValueKey('chat_image_preview_close'));
    for (final control in [
      close,
      find.byKey(const ValueKey('chat_image_preview_zoom_toggle')),
    ]) {
      final button = tester
          .element(control)
          .findAncestorWidgetOfExactType<Material>()!;
      final overWhite = Color.alphaBlend(button.color!, Colors.white);
      expect(
        1.05 / (overWhite.computeLuminance() + 0.05),
        greaterThanOrEqualTo(3),
      );
    }

    await tester.tap(close);
    await tester.pumpAndSettle();
    expect(_statusBarStyle(tester).statusBarIconBrightness, Brightness.dark);
  });
}

SystemUiOverlayStyle _statusBarStyle(WidgetTester tester) {
  final view = tester.view;
  final scale = 2 * view.devicePixelRatio;
  final statusBarCenter = Offset(
    view.physicalSize.width / scale,
    view.padding.top / scale,
  );
  return tester.binding.renderViews.single.debugLayer!
      .find<SystemUiOverlayStyle>(statusBarCenter)!;
}

Widget _app(ThemeData theme, void Function(BuildContext) open) => MaterialApp(
  theme: theme,
  locale: const Locale('en'),
  localizationsDelegates: AppLocalizations.localizationsDelegates,
  supportedLocales: AppLocalizations.supportedLocales,
  home: Scaffold(
    appBar: AppBar(),
    body: Builder(
      builder: (context) =>
          TextButton(onPressed: () => open(context), child: const Text('Open')),
    ),
  ),
);
