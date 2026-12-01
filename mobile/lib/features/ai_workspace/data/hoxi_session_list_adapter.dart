part of 'hoxi_workspace_adapter.dart';

typedef HoxiSessionSnapshot = ({List<AiDevSession> sessions, bool isComplete});

extension HoxiSessionListAdapter on HoxiWorkspaceAdapter {
  /// Also reports whether absences can be trusted when reconciling cached tasks.
  Future<HoxiSessionSnapshot> getSessionSnapshot({
    required bool recentOnly,
    Duration window = HoxiWorkspaceAdapter.defaultRecentSessionWindow,
  }) => _loadSessions(recentOnly: recentOnly, recentWindow: window);

  /// Converts an externally fetched session list and registers its session references.
  List<AiDevSession> registerSessionList(
    Map<dynamic, dynamic> body, {
    required String fallbackProjectKey,
  }) {
    final rawList = body['items'] as List;
    final statusMap = <String, String>{};
    if (body['statuses'] is Map) {
      for (final entry in (body['statuses'] as Map).entries) {
        final k = entry.key.toString().trim();
        final v = entry.value is Map
            ? ((entry.value as Map)['type'] ?? '').toString().trim()
            : (entry.value ?? '').toString().trim();
        if (k.isNotEmpty && v.isNotEmpty) {
          statusMap[k] = v;
        }
      }
    }
    final hasAuthoritativePending = body['pendingApprovals'] is Map;
    final pendingApprovalCounts = <String, int>{};
    if (hasAuthoritativePending) {
      for (final entry in (body['pendingApprovals'] as Map).entries) {
        final k = entry.key.toString().trim();
        final count = (entry.value as num?)?.toInt() ?? 0;
        if (k.isNotEmpty && count > 0) {
          pendingApprovalCounts[k] = count;
        }
      }
    }

    final rawItems =
        <
          ({
            Map<String, dynamic> map,
            String hoxiId,
            String parentHoxiId,
            int intId,
            String workDir,
            DateTime? createdAt,
            DateTime? updatedAt,
          })
        >[];
    final seenIds = <int>{};
    for (final raw in rawList.whereType<Map>()) {
      final map = raw.cast<String, dynamic>();
      final hoxiId = (map['id'] ?? '').toString().trim();
      if (hoxiId.isEmpty) continue;
      final timeMap = map['time'] is Map
          ? (map['time'] as Map).cast<String, dynamic>()
          : const <String, dynamic>{};
      if (map['archived'] == true ||
          ((timeMap['archived'] as num?)?.toInt() ?? 0) > 0) {
        continue;
      }
      final intId = HoxiWorkspaceAdapter.stablePositiveIntId(hoxiId);
      if (!seenIds.add(intId)) continue;
      final parentHoxiId =
          (map['parentID'] ?? map['parentId'] ?? '').toString().trim();
      final workDir =
          (map['directory'] ?? map['worktreePath'] ?? '').toString().trim();
      final createdMs = (timeMap['created'] as num?)?.toInt() ?? 0;
      final updatedMs = (timeMap['updated'] as num?)?.toInt() ?? createdMs;
      rawItems.add((
        map: map,
        hoxiId: hoxiId,
        parentHoxiId: parentHoxiId,
        intId: intId,
        workDir: workDir,
        createdAt: createdMs > 0
            ? DateTime.fromMillisecondsSinceEpoch(createdMs)
            : null,
        updatedAt: updatedMs > 0
            ? DateTime.fromMillisecondsSinceEpoch(updatedMs)
            : null,
      ));
    }

    final parentByHoxiId = <String, String>{
      for (final e in rawItems) e.hoxiId: e.parentHoxiId,
    };
    final builtByHoxiId = <String, AiDevSession>{};

    for (final entry in rawItems) {
      final map = entry.map;
      final hoxiId = entry.hoxiId;
      final intId = entry.intId;
      final workDir = entry.workDir;
      final sourceDir = _HoxiSessionTurnParsing.resolveSourceWorkDir(
        map,
        workDir,
        workDir,
      );
      final rawRuntime = (map['runtime'] ?? '').toString().trim();
      final runtime = rawRuntime.isNotEmpty
          ? rawRuntime
          : (hoxiId.startsWith('ses_nat_') ? 'native' : '');
      final sandboxMode = HoxiSessionDiffScope.resolveSandboxMode(
        map,
        workDir,
      );
      final branch = (map['branch'] ?? '').toString();
      final title = (map['title'] ?? 'New Session').toString();
      final modelId = extractSessionModelFromMap(map, runtime: runtime);
      final diffStats = extractSessionDiffStats(map);
      final rawEffort = (map['reasoningEffort'] ?? '').toString().trim();
      final rawStatus =
          statusMap[hoxiId] ??
          (map['status'] ?? (map['busy'] == true ? 'busy' : '')).toString();
      final rawBusy = isBusySessionStatusValue(rawStatus);
      if (rawBusy) _startedUntilBySessionId.remove(intId);
      final isBusy =
          (rawBusy || _isRecentlyStartedBusy(intId)) &&
          !_isSuppressedBusy(intId);

      final prev = _sessionsById[intId];
      final projectId = prev?.projectId ??
          (sourceDir.isNotEmpty
              ? HoxiWorkspaceAdapter.stablePositiveIntId(sourceDir)
              : HoxiWorkspaceAdapter.stablePositiveIntId(fallbackProjectKey));
      final resolvedTitle = (prev != null &&
              prev.title.trim().isNotEmpty &&
              (prev.hasLocalTitleOverride ||
                  (!isPlaceholderSessionTitle(prev.title) &&
                      isPlaceholderSessionTitle(title))))
          ? prev.title
          : title;
      final resolvedModelId = (prev != null &&
              prev.modelId.isNotEmpty &&
              (prev.hasLocalModelOverride || modelId.isEmpty))
          ? prev.modelId
          : modelId;
      final resolvedRuntime = runtime.isNotEmpty
          ? runtime
          : (prev?.runtime ?? _catalogAdapter.defaultCoreRuntime);
      final approvalPolicy = prev?.approvalPolicy ?? 'safe_auto';
      final hasPendingApproval = (pendingApprovalCounts[hoxiId] ?? 0) > 0;
      final awaitingReply = map['awaitingReply'] == true && entry.parentHoxiId.isEmpty;
      final stage = hasPendingApproval
          ? 'awaiting_approval'
          : isBusy
          ? 'running'
          : (!hasAuthoritativePending &&
                    _knownStageBySessionId[intId] == 'awaiting_approval'
                ? 'awaiting_approval'
                : (awaitingReply ? 'awaiting_reply' : 'idle'));
      _knownStageBySessionId[intId] = stage;
      final hasDiff = diffStats.additions > 0 || diffStats.deletions > 0;

      final nextRef = _HoxiSessionRef(
        hoxiId: hoxiId,
        parentHoxiId: entry.parentHoxiId,
        directory: workDir,
        projectDir: sourceDir.isNotEmpty ? sourceDir : workDir,
        projectId: projectId,
        runtime: resolvedRuntime,
        title: resolvedTitle,
        sandboxMode: sandboxMode,
        branch: branch,
        modelId: resolvedModelId,
        reasoningEffort: rawEffort.isNotEmpty
            ? rawEffort
            : (prev?.reasoningEffort ?? ''),
        approvalPolicy: approvalPolicy,
        revertMessageId: _extractRevertMessageId(map),
        canSteer: _extractCanSteer(map, resolvedRuntime),
        awaitingReply: awaitingReply,
        diffAdditions: hasDiff
            ? diffStats.additions
            : (prev?.diffAdditions ?? 0),
        diffDeletions: hasDiff
            ? diffStats.deletions
            : (prev?.diffDeletions ?? 0),
        hasLocalTitleOverride:
            (prev?.hasLocalTitleOverride ?? false) &&
            title.trim() != prev!.title.trim(),
        hasLocalModelOverride: prev?.hasLocalModelOverride ?? false,
        hasLocalEffortOverride: prev?.hasLocalEffortOverride ?? false,
        createdAt: entry.createdAt,
        updatedAt: entry.updatedAt ?? prev?.updatedAt,
      );
      _sessionsById[intId] = nextRef;
      builtByHoxiId[hoxiId] = _toDevSession(
        intId,
        nextRef,
        stage: stage,
        approvalPolicy: approvalPolicy,
      );
    }

    final childrenByRootHoxiId = <String, List<AiDevSession>>{};
    for (final entry in rawItems) {
      if (entry.parentHoxiId.isEmpty) continue;
      final rootHoxi = HoxiConvoyAdapter.resolveRootHoxiId(
        entry.hoxiId,
        parentByHoxiId,
      );
      if (rootHoxi.isNotEmpty &&
          rootHoxi != entry.hoxiId &&
          builtByHoxiId.containsKey(rootHoxi)) {
        final childDev = builtByHoxiId[entry.hoxiId];
        if (childDev != null) {
          childrenByRootHoxiId
              .putIfAbsent(rootHoxi, () => <AiDevSession>[])
              .add(childDev);
        }
      }
    }

    final sessions = <AiDevSession>[];
    for (final entry in rawItems) {
      if (entry.parentHoxiId.isNotEmpty &&
          builtByHoxiId.containsKey(
            HoxiConvoyAdapter.resolveRootHoxiId(entry.hoxiId, parentByHoxiId),
          )) {
        continue;
      }
      final base = builtByHoxiId[entry.hoxiId];
      if (base == null) continue;
      final children =
          childrenByRootHoxiId[entry.hoxiId] ?? const <AiDevSession>[];
      if (children.length > 1) {
        children.sort((a, b) {
          final aTime =
              a.createdAt ??
              a.updatedAt ??
              DateTime.fromMillisecondsSinceEpoch(0);
          final bTime =
              b.createdAt ??
              b.updatedAt ??
              DateTime.fromMillisecondsSinceEpoch(0);
          return aTime.compareTo(bTime);
        });
      }
      sessions.add(
        children.isEmpty
            ? base
            : base.copyWith(subagents: List<AiDevSession>.unmodifiable(children)),
      );
    }

    sessions.sort((a, b) {
      final aBusy =
          a.status == 'running' ||
          a.currentStage == 'awaiting_approval' ||
          a.runningSubagentsCount > 0 ||
          a.subagents.any((sub) => sub.currentStage == 'awaiting_approval');
      final bBusy =
          b.status == 'running' ||
          b.currentStage == 'awaiting_approval' ||
          b.runningSubagentsCount > 0 ||
          b.subagents.any((sub) => sub.currentStage == 'awaiting_approval');
      if (aBusy != bBusy) return aBusy ? -1 : 1;
      final aTime =
          a.updatedAt ?? a.createdAt ?? DateTime.fromMillisecondsSinceEpoch(0);
      final bTime =
          b.updatedAt ?? b.createdAt ?? DateTime.fromMillisecondsSinceEpoch(0);
      return bTime.compareTo(aTime);
    });

    return List<AiDevSession>.unmodifiable(sessions);
  }

  /// Registers a single externally created Hoxi session (e.g. Work App session)
  /// into this adapter so subsequent selection, streaming, and prompting target
  /// its exact Hoxi ID and workspace directory.
  AiDevSession? registerSingleSession(
    Map<dynamic, dynamic> raw, {
    required String fallbackProjectKey,
  }) {
    final sessions = registerSessionList(
      <String, dynamic>{
        'items': <dynamic>[raw],
        'statuses': const <String, dynamic>{},
      },
      fallbackProjectKey: fallbackProjectKey,
    );
    return sessions.firstOrNull;
  }

  static String _extractRevertMessageId(Map<String, dynamic> map) {
    final revert = map['revert'];
    if (revert is Map) {
      return (revert['messageID'] ?? revert['messageId'] ?? '').toString().trim();
    }
    return '';
  }

  static bool _extractCanSteer(Map<String, dynamic> map, String runtime) {
    final caps = map['capabilities'];
    if (caps is Map && caps['steer'] is bool) {
      return caps['steer'] == true;
    }
    final rt = runtime.trim().toLowerCase();
    return rt == 'native' || rt == 'opencode' || rt == 'codex';
  }

  Future<HoxiSessionSnapshot> _fetchSessionsInternal({
    int? projectId,
    bool recentOnly = false,
    Duration recentWindow = HoxiWorkspaceAdapter.defaultRecentSessionWindow,
  }) async {
    if (_projectsById.isEmpty) await getProjects();
    final targetProjects =
        projectId != null && _projectsById.containsKey(projectId)
        ? [_projectsById[projectId]!]
        : _projectsById.values.toList();
    final sessions = <AiDevSession>[];
    final seenIds = <int>{};
    final now = DateTime.now();
    final statusByDir = <String, Map<String, String>>{};
    final dirTasks = <({CodeProject proj, String dir})>[];
    final seenQueryDirs = <String>{};
    for (final proj in targetProjects) {
      final candidateDirs = <String>[
        proj.workDir,
        for (final extra in proj.sourceDirs)
          if (extra.trim().isNotEmpty) extra.trim(),
      ];
      for (final d in candidateDirs) {
        if (d.isNotEmpty && seenQueryDirs.add(d)) {
          dirTasks.add((proj: proj, dir: d));
        }
      }
    }
    final projectResults = await Future.wait(
      dirTasks.map((task) async {
        try {
          final (response, statusMap) = await (
            _apiClient.get<dynamic>(
              '/api/hoxi/sessions',
              queryParameters: {'directory': task.dir},
            ),
            _fetchSessionStatuses(task.dir),
          ).wait;
          final data = response.data;
          if (data is! List) return null;
          return (
            proj: task.proj,
            dir: task.dir,
            items: data,
            statusMap: statusMap,
          );
        } catch (_) {
          return null;
        }
      }),
    );
    var isComplete =
        dirTasks.isNotEmpty && projectResults.every((p) => p != null);

    final rawItems =
        <
          ({
            CodeProject proj,
            String queryDir,
            Map<String, dynamic> map,
            String hoxiId,
            String parentHoxiId,
            int intId,
            String workDir,
            DateTime? createdAt,
            DateTime? updatedAt,
          })
        >[];
    final hotWorktreeDirs = <String>{};

    for (final item in projectResults) {
      if (item == null) continue;
      if (item.statusMap case final statusMap?) {
        statusByDir[item.dir] = statusMap;
      }
      var projectWorktreeRank = 0;
      for (final raw in item.items) {
        if (raw is! Map || raw['id'] is! String) {
          isComplete = false;
          continue;
        }
        final map = raw.cast<String, dynamic>();
        final hoxiId = (map['id'] as String).trim();
        final awaitingReply = map['awaitingReply'];
        if (hoxiId.isEmpty || (awaitingReply != null && awaitingReply is! bool)) {
          isComplete = false;
          continue;
        }
        final parentHoxiId =
            (map['parentID'] ?? map['parentId'] ?? '').toString().trim();
        final timeMap = map['time'] is Map
            ? (map['time'] as Map).cast<String, dynamic>()
            : const <String, dynamic>{};
        if (map['archived'] == true ||
            ((timeMap['archived'] as num?)?.toInt() ?? 0) > 0) {
          continue;
        }
        final intId = HoxiWorkspaceAdapter.stablePositiveIntId(hoxiId);
        if (!seenIds.add(intId)) continue;
        final workDir = (map['directory'] ?? map['worktreePath'] ?? item.dir)
            .toString()
            .trim();
        final createdMs = (timeMap['created'] as num?)?.toInt() ?? 0;
        final updatedMs = (timeMap['updated'] as num?)?.toInt() ?? createdMs;
        final createdAt = createdMs > 0
            ? DateTime.fromMillisecondsSinceEpoch(createdMs)
            : null;
        final updatedAt = updatedMs > 0
            ? DateTime.fromMillisecondsSinceEpoch(updatedMs)
            : null;
        rawItems.add((
          proj: item.proj,
          queryDir: item.dir,
          map: map,
          hoxiId: hoxiId,
          parentHoxiId: parentHoxiId,
          intId: intId,
          workDir: workDir,
          createdAt: createdAt,
          updatedAt: updatedAt,
        ));
        if (workDir.isNotEmpty && workDir != item.dir) {
          if (parentHoxiId.isEmpty) projectWorktreeRank++;
          final prev = _sessionsById[intId];
          final knownStage = _knownStageBySessionId[intId] ?? '';
          final isHot =
              (parentHoxiId.isEmpty && projectWorktreeRank <= 3) ||
              isRecentTimestamp(
                updatedAt ?? createdAt ?? prev?.updatedAt,
                now: now,
                window: recentWindow,
              ) ||
              isBusySessionStatusValue(knownStage) ||
              knownStage == 'awaiting_approval' ||
              _isRecentlyStartedBusy(intId) ||
              isBusySessionStatusValue(
                (map['status'] ?? (map['busy'] == true ? 'busy' : ''))
                    .toString(),
              );
          if (isHot && !statusByDir.containsKey(workDir)) {
            hotWorktreeDirs.add(workDir);
          }
        }
      }
    }

    if (hotWorktreeDirs.isNotEmpty) {
      final extraEntries = await Future.wait(
        hotWorktreeDirs.map(
          (dir) async => MapEntry(dir, await _fetchSessionStatuses(dir)),
        ),
      );
      for (final entry in extraEntries) {
        if (entry.value case final statusMap?) {
          statusByDir[entry.key] = statusMap;
        }
      }
    }

    final parentByHoxiId = <String, String>{
      for (final e in rawItems) e.hoxiId: e.parentHoxiId,
    };
    final builtByHoxiId = <String, AiDevSession>{};

    for (final entry in rawItems) {
      final proj = entry.proj;
      final map = entry.map;
      final hoxiId = entry.hoxiId;
      final intId = entry.intId;
      final workDir = entry.workDir;
      final createdAt = entry.createdAt;
      final updatedAt = entry.updatedAt;
      final effectiveDir = workDir.isNotEmpty ? workDir : entry.queryDir;
      final sourceDir = _HoxiSessionTurnParsing.resolveSourceWorkDir(
        map,
        workDir,
        entry.queryDir,
      );
      final rawRt = (map['runtime'] ?? '').toString().trim();
      final runtime = rawRt.isNotEmpty
          ? rawRt
          : (hoxiId.startsWith('ses_nat_')
                ? 'native'
                : _catalogAdapter.defaultCoreRuntime);
      final sandboxMode = HoxiSessionDiffScope.resolveSandboxMode(map, workDir);
      final branch = (map['branch'] ?? '').toString();
      final title = (map['title'] ?? 'New Session').toString();
      final modelId = extractSessionModelFromMap(map, runtime: runtime);
      final diffStats = extractSessionDiffStats(map);
      final rawEffort = (map['reasoningEffort'] ?? '').toString().trim();
      final rawStatus =
          statusByDir[effectiveDir]?[hoxiId] ??
          statusByDir[entry.queryDir]?[hoxiId] ??
          statusByDir[proj.workDir]?[hoxiId] ??
          (map['status'] ?? (map['busy'] == true ? 'busy' : '')).toString();
      final hasAuthoritativeStatus =
          statusByDir.containsKey(effectiveDir) ||
          statusByDir.containsKey(entry.queryDir) ||
          statusByDir.containsKey(proj.workDir);
      final rawBusy =
          isBusySessionStatusValue(rawStatus) ||
          (!hasAuthoritativeStatus &&
              isBusySessionStatusValue(_knownStageBySessionId[intId]));
      if (rawBusy) _startedUntilBySessionId.remove(intId);
      final isBusy =
          (rawBusy || _isRecentlyStartedBusy(intId)) &&
          !_isSuppressedBusy(intId);
      final prev = _sessionsById[intId];
      final keepTitle =
          prev != null &&
          prev.title.trim().isNotEmpty &&
          (prev.hasLocalTitleOverride ||
              (!isPlaceholderSessionTitle(prev.title) &&
                  isPlaceholderSessionTitle(title)));
      final keepModel =
          prev != null &&
          prev.modelId.isNotEmpty &&
          (prev.hasLocalModelOverride || modelId.isEmpty);
      final keepEffort =
          prev != null &&
          (prev.hasLocalEffortOverride ||
              (prev.reasoningEffort.isNotEmpty && rawEffort.isEmpty));
      final resolvedTitle = keepTitle ? prev.title : title;
      final resolvedModelId = keepModel ? prev.modelId : modelId;
      final resolvedRuntime = keepModel && prev.runtime.isNotEmpty
          ? prev.runtime
          : CodeModelCatalog.resolveRuntimeForModel(
              model: resolvedModelId,
              explicitExecutorId: runtime,
              executors: _catalogAdapter.cachedExecutors,
              fallbackRuntime: runtime.isEmpty
                  ? (prev?.runtime ?? _catalogAdapter.defaultCoreRuntime)
                  : runtime,
              openCodeDaemonReady: _catalogAdapter.openCodeDaemonReady,
            );
      final reasoningEffort = keepEffort
          ? prev.reasoningEffort
          : (rawEffort.isNotEmpty ? rawEffort : (prev?.reasoningEffort ?? ''));
      final approvalPolicy = prev?.approvalPolicy ?? 'safe_auto';
      final awaitingReply = map['awaitingReply'] == true && entry.parentHoxiId.isEmpty;
      final stage = isBusy
          ? 'running'
          : (_knownStageBySessionId[intId] == 'awaiting_approval'
                ? 'awaiting_approval'
                : (awaitingReply ? 'awaiting_reply' : 'idle'));
      _knownStageBySessionId[intId] = stage;
      final hasDiff = diffStats.additions > 0 || diffStats.deletions > 0;
      final nextRef = _HoxiSessionRef(
        hoxiId: hoxiId,
        parentHoxiId: entry.parentHoxiId,
        directory: effectiveDir,
        projectDir: sourceDir.isNotEmpty ? sourceDir : entry.queryDir,
        projectId: proj.id,
        runtime: resolvedRuntime,
        title: resolvedTitle,
        sandboxMode: sandboxMode,
        branch: branch,
        modelId: resolvedModelId,
        reasoningEffort: reasoningEffort,
        approvalPolicy: approvalPolicy,
        revertMessageId: _extractRevertMessageId(map),
        canSteer: _extractCanSteer(map, resolvedRuntime),
        awaitingReply: awaitingReply,
        diffAdditions: hasDiff
            ? diffStats.additions
            : (prev?.diffAdditions ?? 0),
        diffDeletions: hasDiff
            ? diffStats.deletions
            : (prev?.diffDeletions ?? 0),
        hasLocalTitleOverride:
            (prev?.hasLocalTitleOverride ?? false) &&
            title.trim() != prev!.title.trim(),
        hasLocalModelOverride: prev?.hasLocalModelOverride ?? false,
        hasLocalEffortOverride: prev?.hasLocalEffortOverride ?? false,
        createdAt: createdAt,
        updatedAt: updatedAt ?? prev?.updatedAt,
      );
      _sessionsById[intId] = nextRef;
      builtByHoxiId[hoxiId] = _toDevSession(
        intId,
        nextRef,
        stage: stage,
        approvalPolicy: approvalPolicy,
      );
    }

    final childrenByRootHoxiId = <String, List<AiDevSession>>{};
    for (final entry in rawItems) {
      if (entry.parentHoxiId.isEmpty) continue;
      final rootHoxi = HoxiConvoyAdapter.resolveRootHoxiId(
        entry.hoxiId,
        parentByHoxiId,
      );
      if (rootHoxi.isNotEmpty &&
          rootHoxi != entry.hoxiId &&
          builtByHoxiId.containsKey(rootHoxi)) {
        final childDev = builtByHoxiId[entry.hoxiId];
        if (childDev != null) {
          childrenByRootHoxiId
              .putIfAbsent(rootHoxi, () => <AiDevSession>[])
              .add(childDev);
        }
      }
    }

    for (final entry in rawItems) {
      if (entry.parentHoxiId.isNotEmpty) continue;
      final base = builtByHoxiId[entry.hoxiId];
      if (base == null) continue;
      final children =
          childrenByRootHoxiId[entry.hoxiId] ?? const <AiDevSession>[];
      if (children.length > 1) {
        children.sort((a, b) {
          final aTime =
              a.createdAt ??
              a.updatedAt ??
              DateTime.fromMillisecondsSinceEpoch(0);
          final bTime =
              b.createdAt ??
              b.updatedAt ??
              DateTime.fromMillisecondsSinceEpoch(0);
          return aTime.compareTo(bTime);
        });
      }
      final devSession = children.isEmpty
          ? base
          : base.copyWith(subagents: List<AiDevSession>.unmodifiable(children));
      final anyHotChild = children.any(
        (c) => isHotAiDevSession(c, now: now, window: recentWindow),
      );
      if (!recentOnly ||
          anyHotChild ||
          isHotAiDevSession(devSession, now: now, window: recentWindow)) {
        sessions.add(devSession);
      }
    }

    sessions.sort((a, b) {
      final aBusy =
          a.status == 'running' ||
          a.currentStage == 'awaiting_approval' ||
          a.runningSubagentsCount > 0;
      final bBusy =
          b.status == 'running' ||
          b.currentStage == 'awaiting_approval' ||
          b.runningSubagentsCount > 0;
      if (aBusy != bBusy) return aBusy ? -1 : 1;
      final aTime =
          a.updatedAt ?? a.createdAt ?? DateTime.fromMillisecondsSinceEpoch(0);
      final bTime =
          b.updatedAt ?? b.createdAt ?? DateTime.fromMillisecondsSinceEpoch(0);
      return bTime.compareTo(aTime);
    });
    return (sessions: sessions, isComplete: isComplete);
  }

  Future<void> _syncSessionRuntime(
    String hoxiId,
    String directory,
    String runtime,
    String modelId,
  ) async {
    if (hoxiId.isEmpty) return;
    final modelPayload = _HoxiSessionTurnParsing.buildPromptModelPayload(
      runtime,
      modelId,
    );
    try {
      await _apiClient.post<Map<String, dynamic>>(
        '/api/hoxi/sessions/$hoxiId/runtime',
        queryParameters: {'directory': directory},
        data: {
          'runtime': runtime,
          if (modelPayload != null) ...{
            if ((modelPayload['providerID'] ?? '').isNotEmpty)
              'providerID': modelPayload['providerID'],
            if ((modelPayload['modelID'] ?? '').isNotEmpty)
              'modelID': modelPayload['modelID'],
          },
        },
      );
    } catch (_) {}
  }
}
