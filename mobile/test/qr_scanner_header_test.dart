import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/l10n/l10n.dart';
import 'package:hoxi/core/theme/app_theme.dart';
import 'package:hoxi/features/auth/models/node_link_kind.dart';
import 'package:hoxi/features/auth/presentation/controllers/auth_controller.dart';
import 'package:hoxi/features/auth/presentation/screens/qr_scanner_screen.dart';

void main() {
  for (final brightness in Brightness.values) {
    testWidgets('scanner header is legible in ${brightness.name} mode', (
      tester,
    ) async {
      const scannerChannel = MethodChannel(
        'dev.steenbakker.mobile_scanner/scanner/method',
      );
      final messenger = tester.binding.defaultBinaryMessenger;
      messenger.setMockMethodCallHandler(scannerChannel, (call) async {
        // Exercise the header without opening a native camera in widget tests.
        return switch (call.method) {
          'state' => 0,
          'request' => false,
          _ => null,
        };
      });
      addTearDown(
        () => messenger.setMockMethodCallHandler(scannerChannel, null),
      );

      final theme = brightness == Brightness.dark
          ? AppTheme.darkTheme
          : AppTheme.lightTheme;
      await tester.pumpWidget(
        ProviderScope(
          overrides: [
            authControllerProvider.overrideWith(_IdleAuthController.new),
          ],
          child: MaterialApp(
            theme: theme,
            locale: const Locale('en'),
            localizationsDelegates: AppLocalizations.localizationsDelegates,
            supportedLocales: AppLocalizations.supportedLocales,
            home: Scaffold(
              body: Builder(
                builder: (context) => TextButton(
                  onPressed: () =>
                      QRScannerScreen.open(context, kind: NodeLinkKind.hoxi),
                  child: const Text('Open scanner'),
                ),
              ),
            ),
          ),
        ),
      );
      await tester.tap(find.text('Open scanner'));
      await tester.pumpAndSettle();

      final header = find.byType(AppBar);
      final background = tester
          .widget<Material>(
            find.descendant(of: header, matching: find.byType(Material)).first,
          )
          .color!;
      Color renderedColor(Finder widget) => tester
          .widget<RichText>(
            find.descendant(of: widget, matching: find.byType(RichText)),
          )
          .text
          .style!
          .color!;

      final back = find.byType(BackButton);
      for (final control in [
        back,
        find.byIcon(Icons.pin_outlined),
        find.byIcon(Icons.assignment_outlined),
        find.byIcon(Icons.flashlight_off_outlined),
      ]) {
        expect(
          _contrast(renderedColor(control), background),
          greaterThanOrEqualTo(3),
        );
      }
      final title = find.text(tester.element(header).l10n.loginScanHoxiQr);
      expect(
        _contrast(renderedColor(title), background),
        greaterThanOrEqualTo(4.5),
      );
      final overlay = tester.widget<AnnotatedRegion<SystemUiOverlayStyle>>(
        find.descendant(
          of: header,
          matching: find.byWidgetPredicate(
            (w) => w is AnnotatedRegion<SystemUiOverlayStyle>,
          ),
        ),
      );
      expect(overlay.value, theme.appBarTheme.systemOverlayStyle);
      expect(background, theme.appBarTheme.backgroundColor);

      await tester.tap(back);
      await tester.pumpAndSettle();
      expect(find.byType(QRScannerScreen), findsNothing);
      expect(find.text('Open scanner'), findsOneWidget);
    });
  }
}

double _contrast(Color foreground, Color background) {
  final a = foreground.computeLuminance();
  final b = background.computeLuminance();
  return (math.max(a, b) + 0.05) / (math.min(a, b) + 0.05);
}

class _IdleAuthController extends AuthController {
  @override
  AuthState build() => const AuthState();
}
