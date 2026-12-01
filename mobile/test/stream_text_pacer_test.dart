import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/l10n/l10n.dart';
import 'package:hoxi/shared/widgets/stream_text_pacer.dart';

void main() {
  test('StreamTextPacer 对齐 PC 端：原子跳过完整 Markdown 行内标记并按帧平滑吐字', () {
    final pacer = StreamTextPacer();
    const chunk = '先看 `main.dart` 和 **关键配置**，然后执行下一步。';
    expect(pacer.push(chunk, 0), isTrue);
    expect(pacer.pending, isTrue);
    expect(pacer.shown, greaterThan(0));
    expect(pacer.shown, lessThan(chunk.length));

    var t = 0.0;
    while (pacer.pending && t < 2000) {
      t += 16.67;
      final next = pacer.step(t);
      final slice = chunk.substring(0, next);
      expect(slice.endsWith('`main.da'), isFalse);
      expect(slice.endsWith('**关键配'), isFalse);
    }
    expect(pacer.displayedText, chunk);
    expect(
      extractLiveReasoningTicker(
        '### 1. 检查路由\n正在分析控制器\n**2. 验证流式吐字**\n细节行',
        isStreaming: true,
      ),
      '2. 验证流式吐字',
    );
  });

  test('formatSimpleDateTime & formatTurnClockTime 输出简洁日期时间并区分跨年', () {
    final now = DateTime(2026, 12, 1, 10, 35);
    expect(
      formatSimpleDateTime(DateTime(2026, 12, 1, 9, 5), now: now),
      '12-01 09:05',
    );
    expect(
      formatTurnClockTime(DateTime(2026, 11, 28, 22, 18), now: now),
      '11-28 22:18',
    );
    expect(
      formatSimpleDateTime(DateTime(2025, 12, 30, 18, 10), now: now),
      '2025-12-30 18:10',
    );
    expect(formatSimpleDateTime(null, now: now), isEmpty);
    expect(
      formatSimpleDateTime(DateTime.fromMillisecondsSinceEpoch(0), now: now),
      isEmpty,
    );
  });

  testWidgets('AssistantTurnFooter 在回复结尾展示简洁日期时间', (tester) async {
    final now = DateTime.now();
    final ts = DateTime(now.year, 12, 1, 10, 35);
    await tester.pumpWidget(
      MaterialApp(
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: AssistantTurnFooter(
            copied: false,
            onCopy: () {},
            durationMs: 3200,
            totalTokens: 1400,
            timestamp: ts,
          ),
        ),
      ),
    );
    expect(find.text('12-01 10:35'), findsOneWidget);
    expect(find.text('3.2s'), findsOneWidget);
    expect(find.text('1.4k tok'), findsOneWidget);
  });
}
