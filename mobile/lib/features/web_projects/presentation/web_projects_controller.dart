import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../data/web_projects_repository.dart';
import '../models/web_project.dart';

final webProjectsRepositoryProvider = Provider(
  (ref) => WebProjectsRepository(),
);

final webProjectsProvider =
    AsyncNotifierProvider<WebProjectsController, List<WebProject>>(
      WebProjectsController.new,
    );

Future<void> refreshWebProjects(WidgetRef ref) async {
  try {
    ref.invalidate(webProjectsProvider);
    await ref.read(webProjectsProvider.future);
  } catch (_) {
    // AsyncValue already carries the load failure for the panel to display.
  }
}

class WebProjectsController extends AsyncNotifier<List<WebProject>> {
  WebProjectsRepository get _repository =>
      ref.read(webProjectsRepositoryProvider);

  @override
  Future<List<WebProject>> build() => _repository.list();

  Future<void> save(WebProject project, {WebProject? replacing}) async {
    final projects = await _repository.save(project, replacing: replacing);
    if (ref.mounted) state = AsyncData(projects);
  }

  Future<void> remove(WebProject project) async {
    final projects = await _repository.remove(project);
    if (ref.mounted) state = AsyncData(projects);
  }
}
