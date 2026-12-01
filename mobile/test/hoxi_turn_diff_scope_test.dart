import 'package:dio/dio.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:hoxi/core/network/api_client.dart';
import 'package:hoxi/core/network/api_exception.dart';
import 'package:hoxi/core/network/api_response.dart';
import 'package:hoxi/features/ai_workspace/data/hoxi_git_artifact_adapter.dart';
import 'package:hoxi/features/ai_workspace/models/code_git_review.dart';
import 'package:hoxi/features/ai_workspace/presentation/controllers/ai_workspace_state.dart';

class _StubTurnApiClient implements ApiClient {
  Future<ApiResponse<dynamic>> Function(
    String path,
    Map<String, dynamic>? queryParameters,
  )? onGet;

  @override
  Future<ApiResponse<T>> get<T>(
    String path, {
    Map<String, dynamic>? queryParameters,
    Options? options,
  }) async {
    final handler = onGet;
    if (handler == null) throw ApiException(code: 404, msg: 'unexpected GET $path');
    final res = await handler(path, queryParameters);
    return ApiResponse<T>(code: res.code, msg: res.msg, data: res.data as T?);
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

CodeGitFile _gitFile(String path, int additions, int deletions) => CodeGitFile(
  path: path,
  oldPath: '',
  workspacePath: path,
  indexStatus: ' ',
  worktreeStatus: 'M',
  staged: false,
  changed: true,
  untracked: false,
  additions: additions,
  deletions: deletions,
);

Map<String, dynamic> _userTurn(String id, {bool continueTask = false}) => {
  'info': {
    'id': id,
    'role': 'user',
    if (continueTask) 'continueTask': true,
  },
  'parts': const [],
};

Map<String, dynamic> _editTurn(
  String id,
  List<Map<String, dynamic>> parts,
) => {
  'info': {'id': id, 'role': 'assistant'},
  'parts': parts,
};

Map<String, dynamic> _nativeEditPart({
  required String filePath,
  required String before,
  required String after,
  required int additions,
  required int deletions,
  String tool = 'edit',
}) => {
  'type': 'tool',
  'tool': tool,
  'state': {
    'status': 'completed',
    'input': {'filePath': filePath},
    'metadata': {
      'filediff': {
        'file': filePath,
        'filePath': filePath,
        'before': before,
        'after': after,
        'additions': additions,
        'deletions': deletions,
      },
    },
  },
};

void main() {
  test(
    'uses per-turn tool metadata counts instead of cumulative git diff HEAD across sessions or turns',
    () {
      const b0 = 'line1\nline2\n';
      const b1 = 'line1\nline2\nturn2_add\n';
      final turns = [
        _userTurn('u1'),
        _editTurn('a1', [
          _nativeEditPart(
            filePath: 'src/shared.go',
            before: 'base\n',
            after: 'base\n+50 lines from turn 1\n',
            additions: 50,
            deletions: 10,
          ),
          _nativeEditPart(
            filePath: 'src/turn1_only.go',
            before: 'old\n',
            after: 'new\n',
            additions: 20,
            deletions: 5,
          ),
        ]),
        _userTurn('u2'),
        _editTurn('a2', [
          _nativeEditPart(
            filePath: 'src/shared.go',
            before: b0,
            after: b1,
            additions: 1,
            deletions: 0,
          ),
        ]),
      ];

      final scope = HoxiSessionDiffScope.fromLatestTurn(
        turns,
        projectDir: '/repo',
        worktreeDir: '/repo',
      );
      // Cumulative /diff response reflects uncommitted Turn 1 + Turn 2 (or Session 1 + Session 2).
      final filtered = scope.filterTurnFiles(
        [
          _gitFile('src/shared.go', 51, 10),
          _gitFile('src/turn1_only.go', 20, 5),
        ],
        projectDir: '/repo',
        worktreeDir: '/repo',
      );

      expect(filtered.map((f) => f.path).toList(), ['src/shared.go']);
      expect(filtered.single.additions, 1);
      expect(filtered.single.deletions, 0);
    },
  );

  test(
    'computes net Myers diff for repeated contiguous edits and drops completely reverted files',
    () {
      const b0 = 'a\nb\nc\n';
      const b1 = 'a\nx\ny\nb\nc\n';
      const b2 = 'a\nx\nz\nb\nc\n';

      final repeatedScope = HoxiSessionDiffScope.fromLatestTurn(
        [
          _userTurn('u1'),
          _editTurn('a1', [
            _nativeEditPart(
              filePath: 'src/app.ts',
              before: b0,
              after: b1,
              additions: 2,
              deletions: 0,
            ),
            _nativeEditPart(
              filePath: 'src/app.ts',
              before: b1,
              after: b2,
              additions: 1,
              deletions: 1,
            ),
          ]),
        ],
        projectDir: '/repo',
        worktreeDir: '/repo',
      );
      final repeated = repeatedScope.filterTurnFiles(
        [_gitFile('src/app.ts', 99, 99)],
        projectDir: '/repo',
        worktreeDir: '/repo',
      );
      expect(repeated, hasLength(1));
      expect(repeated.single.additions, 2);
      expect(repeated.single.deletions, 0);

      final revertedScope = HoxiSessionDiffScope.fromLatestTurn(
        [
          _userTurn('u1'),
          _editTurn('a1', [
            _nativeEditPart(
              filePath: 'src/reverted.ts',
              before: b0,
              after: b1,
              additions: 2,
              deletions: 0,
            ),
            _nativeEditPart(
              filePath: 'src/reverted.ts',
              before: b1,
              after: b0,
              additions: 0,
              deletions: 2,
            ),
          ]),
        ],
        projectDir: '/repo',
        worktreeDir: '/repo',
      );
      final reverted = revertedScope.filterTurnFiles(
        [_gitFile('src/reverted.ts', 15, 3)],
        projectDir: '/repo',
        worktreeDir: '/repo',
      );
      expect(reverted, isEmpty);
    },
  );

  test(
    'does not leak previous turn files when latest turn invokes a subagent, and scopes child edits cleanly',
    () async {
      final turns = [
        _userTurn('u1'),
        _editTurn('a1', [
          _nativeEditPart(
            filePath: 'src/prior_turn.dart',
            before: 'a\n',
            after: 'a\nb\n',
            additions: 1,
            deletions: 0,
          ),
        ]),
        _userTurn('u2'),
        _editTurn('a2', [
          {
            'type': 'tool',
            'tool': 'task',
            'state': {
              'status': 'running',
              'input': {'description': 'Inspect files'},
              'metadata': {'sessionId': 'ses_sub_2'},
            },
          },
        ]),
      ];

      // Without child edits (e.g. read-only subagent), Turn 1 files must never leak.
      final withoutChild = HoxiSessionDiffScope.fromLatestTurn(
        turns,
        projectDir: '/repo',
        worktreeDir: '/repo',
      );
      expect(
        withoutChild.filterTurnFiles(
          [_gitFile('src/prior_turn.dart', 1, 0)],
          projectDir: '/repo',
          worktreeDir: '/repo',
        ),
        isEmpty,
      );

      // With child edits resolved via HoxiGitArtifactAdapter, only child edits appear.
      final api = _StubTurnApiClient();
      api.onGet = (path, query) async {
        expect(path, '/api/hoxi/sessions/ses_sub_2/message');
        return ApiResponse<dynamic>(
          code: 200,
          msg: 'ok',
          data: [
            _editTurn('child_a1', [
              _nativeEditPart(
                filePath: 'src/sub_only.dart',
                before: 'old\n',
                after: 'new1\nnew2\n',
                additions: 2,
                deletions: 1,
              ),
            ]),
          ],
        );
      };
      final adapter = HoxiGitArtifactAdapter(api);
      final resolved = await adapter.resolveLatestTurnScope(
        turns,
        projectDir: '/repo',
        worktreeDir: '/repo',
      );
      final filtered = resolved.filterTurnFiles(
        [
          _gitFile('src/prior_turn.dart', 1, 0),
          _gitFile('src/sub_only.dart', 30, 5),
        ],
        projectDir: '/repo',
        worktreeDir: '/repo',
      );
      expect(filtered.map((f) => f.path).toList(), ['src/sub_only.dart']);
      expect(filtered.single.additions, 2);
      expect(filtered.single.deletions, 1);
    },
  );

  test(
    'supports native apply_patch input.patch and respects continueTask cycle boundaries',
    () {
      const patchText =
          '*** Begin Patch\n'
          '*** Update File: src/native_patch.go\n'
          '@@\n'
          '-old\n'
          '+new1\n'
          '+new2\n'
          '*** End Patch\n';
      final turns = [
        _userTurn('u1'),
        _editTurn('a1', [
          {
            'type': 'tool',
            'tool': 'apply_patch',
            'state': {
              'status': 'completed',
              'input': {'patch': patchText},
              'metadata': const <String, dynamic>{},
            },
          },
        ]),
        _userTurn('u2', continueTask: true),
        _editTurn('a2', [
          _nativeEditPart(
            filePath: 'src/continued.go',
            before: 'a\n',
            after: 'a\nb\n',
            additions: 1,
            deletions: 0,
          ),
        ]),
      ];

      final scope = HoxiSessionDiffScope.fromLatestTurn(
        turns,
        projectDir: '/repo',
        worktreeDir: '/repo',
      );
      final filtered = scope.filterTurnFiles(
        const [],
        projectDir: '/repo',
        worktreeDir: '/repo',
      );
      expect(
        filtered.map((f) => '${f.path}:+${f.additions}-${f.deletions}').toList(),
        ['src/native_patch.go:+2-1', 'src/continued.go:+1-0'],
      );
    },
  );

  test(
    'AiWorkspaceState completedTurnChangedFiles respects empty Hoxi turn list instead of falling back to prior turns',
    () {
      final hoxiNoEditsTurn = AiWorkspaceState(
        changedFiles: const ['src/turn1.ts'],
        changedFileStats: [_gitFile('src/turn1.ts', 10, 2)],
        diffAdditions: 10,
        diffDeletions: 2,
        turnChangedFiles: const [],
        turnChangedFileStats: const [],
        turnDiffAdditions: 0,
        turnDiffDeletions: 0,
      );
      expect(hoxiNoEditsTurn.completedTurnChangedFiles, isEmpty);
      expect(hoxiNoEditsTurn.completedTurnChangedFileStats, isEmpty);
      expect(hoxiNoEditsTurn.completedTurnDiffAdditions, 0);
      expect(hoxiNoEditsTurn.completedTurnDiffDeletions, 0);

      final legacyNullTurn = AiWorkspaceState(
        changedFiles: const ['src/legacy.ts'],
        changedFileStats: [_gitFile('src/legacy.ts', 4, 1)],
        diffAdditions: 4,
        diffDeletions: 1,
      );
      expect(legacyNullTurn.completedTurnChangedFiles, ['src/legacy.ts']);
      expect(legacyNullTurn.completedTurnDiffAdditions, 4);
      expect(legacyNullTurn.completedTurnDiffDeletions, 1);
    },
  );

  test(
    'counts EOF trailing newline and pure CRLF/LF changes and keeps pure renames and empty add/delete patches',
    () {
      expect(
        countNetTextDiffLines('a\nb', 'a\nb\n'),
        (additions: 1, deletions: 1),
      );
      expect(
        countNetTextDiffLines('a\nb\n', 'a\nb'),
        (additions: 1, deletions: 1),
      );
      expect(
        countNetTextDiffLines('a\r\nb\r\n', 'a\nb\n'),
        (additions: 2, deletions: 2),
      );
      expect(
        countNetTextDiffLines('a\r\nb\r\n', 'a\nb\nc\n'),
        (additions: 1, deletions: 0),
      );

      const patch =
          '*** Begin Patch\n'
          '*** Add File: src/empty_added.txt\n'
          '*** Delete File: src/empty_deleted.txt\n'
          '*** Update File: src/old_name.dart\n'
          '*** Move to: src/new_name.dart\n'
          '*** End Patch\n';
      final parsed = parseApplyPatchChanges(patch);
      expect(parsed, hasLength(3));
      expect(parsed[0].path, 'src/empty_added.txt');
      expect(parsed[0].worktreeStatus, 'A');
      expect(parsed[1].path, 'src/empty_deleted.txt');
      expect(parsed[1].worktreeStatus, 'D');
      expect(parsed[2].path, 'src/new_name.dart');
      expect(parsed[2].worktreeStatus, 'R');
      expect(parsed[2].movedFrom, 'src/old_name.dart');

      final scope = HoxiSessionDiffScope.fromLatestTurn(
        [
          _userTurn('u1'),
          _editTurn('a1', [
            {
              'type': 'tool',
              'tool': 'apply_patch',
              'state': {
                'status': 'completed',
                'input': {'patch': patch},
                'metadata': const <String, dynamic>{},
              },
            },
          ]),
        ],
        projectDir: '/repo',
        worktreeDir: '/repo',
      );
      final files = scope.filterTurnFiles(
        const [],
        projectDir: '/repo',
        worktreeDir: '/repo',
      );
      expect(
        files.map((f) => '${f.worktreeStatus}:${f.oldPath}->${f.path}').toList(),
        [
          'A:->src/empty_added.txt',
          'D:->src/empty_deleted.txt',
          'R:src/old_name.dart->src/new_name.dart',
        ],
      );
    },
  );
}
