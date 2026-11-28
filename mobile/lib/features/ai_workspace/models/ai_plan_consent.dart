/// Structured implementation plan attached to a `plan_consent` question request.
///
/// Mirrors desktop `PlanConsentPreview` (`web/src/components/approval/plan-consent-preview.tsx`)
/// and backend `internal/runner/question_gate.go` (`req["plan"]`, `req["kind"] == "plan_consent"`).
class AiPlanConsent {
  final String title;
  final String summary;
  final List<String> steps;
  final List<String> files;
  final List<String> risks;

  const AiPlanConsent({
    this.title = '',
    this.summary = '',
    this.steps = const [],
    this.files = const [],
    this.risks = const [],
  });

  bool get hasContent => title.isNotEmpty || steps.isNotEmpty;

  static AiPlanConsent? fromDynamic(Object? raw) {
    if (raw is! Map) return null;
    final map = raw.cast<String, dynamic>();
    List<String> readList(String key) {
      final v = map[key];
      if (v is! List) return const <String>[];
      return v
          .map((e) => (e ?? '').toString().trim())
          .where((s) => s.isNotEmpty)
          .toList(growable: false);
    }

    final title = (map['title'] ?? '').toString().trim();
    final summary = (map['summary'] ?? '').toString().trim();
    final steps = readList('steps');
    final files = readList('files');
    final risks = readList('risks');
    if (title.isEmpty && steps.isEmpty) return null;
    return AiPlanConsent(
      title: title,
      summary: summary,
      steps: steps,
      files: files,
      risks: risks,
    );
  }
}
