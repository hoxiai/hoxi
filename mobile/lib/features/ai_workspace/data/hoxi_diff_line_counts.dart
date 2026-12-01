import 'dart:typed_data';

/// Per-file net change extracted from editing tool calls within a turn cycle.
class HoxiTurnFileChange {
  final String path;
  final String worktreeStatus;
  final int additions;
  final int deletions;
  final String? before;
  final String? after;
  final bool fullSnapshot;
  final String? movedFrom;

  const HoxiTurnFileChange({
    required this.path,
    required this.worktreeStatus,
    required this.additions,
    required this.deletions,
    this.before,
    this.after,
    this.fullSnapshot = false,
    this.movedFrom,
  });

  bool get hasChange =>
      additions > 0 ||
      deletions > 0 ||
      worktreeStatus == 'A' ||
      worktreeStatus == 'D' ||
      worktreeStatus == 'R' ||
      (movedFrom != null && movedFrom!.isNotEmpty && movedFrom != path) ||
      (before != null && after != null && before != after);
}

List<String> _splitLines(String text, {required bool normalizeCRLF}) {
  if (text.isEmpty) return const [];
  final src = normalizeCRLF ? text.replaceAll('\r\n', '\n') : text;
  final lines = <String>[];
  var start = 0;
  for (var i = 0; i < src.length; i++) {
    if (src.codeUnitAt(i) == 10) {
      lines.add(src.substring(start, i + 1));
      start = i + 1;
    }
  }
  if (start < src.length) {
    lines.add(src.substring(start));
  }
  return lines;
}

({int additions, int deletions})? _countLineSliceDiff(
  List<String> a,
  List<String> b,
  int maxEditDistance,
) {
  var prefix = 0;
  while (prefix < a.length && prefix < b.length && a[prefix] == b[prefix]) {
    prefix++;
  }
  var suffix = 0;
  while (suffix < a.length - prefix &&
      suffix < b.length - prefix &&
      a[a.length - 1 - suffix] == b[b.length - 1 - suffix]) {
    suffix++;
  }

  final n = a.length - prefix - suffix;
  final m = b.length - prefix - suffix;
  if (n == 0) return (additions: m, deletions: 0);
  if (m == 0) return (additions: 0, deletions: n);

  final maxD = (n + m) < maxEditDistance ? (n + m) : maxEditDistance;
  final offset = maxD;
  final v = Int32List(2 * maxD + 1);
  v.fillRange(0, v.length, -1);
  v[offset] = 0;

  for (var d = 1; d <= maxD; d++) {
    for (var k = -d; k <= d; k += 2) {
      var x = -1;
      if (k < d) {
        final downX = v[offset + k + 1];
        if (downX >= 0 && downX - k <= m) {
          x = downX;
        }
      }
      if (k > -d) {
        final prevX = v[offset + k - 1];
        if (prevX >= 0 && prevX < n) {
          final rightX = prevX + 1;
          if (rightX - k <= m && rightX > x) {
            x = rightX;
          }
        }
      }
      if (x < 0) {
        v[offset + k] = -1;
        continue;
      }
      var y = x - k;
      while (x < n && y < m && a[prefix + x] == b[prefix + y]) {
        x++;
        y++;
      }
      v[offset + k] = x;
      if (x == n && y == m) {
        return (
          additions: (d + m - n) >> 1,
          deletions: (d - m + n) >> 1,
        );
      }
    }
  }
  return null;
}

/// Computes exact net line additions/deletions between two full-file snapshots
/// via bounded forward Myers O(ND) shortest-edit-script distance.
/// Preserves EOF newline changes and pure CRLF/LF conversions instead of +0/-0.
/// Returns null if the edit distance exceeds [maxEditDistance].
({int additions, int deletions})? countNetTextDiffLines(
  String before,
  String after, {
  int maxEditDistance = 2000,
}) {
  if (before == after) return (additions: 0, deletions: 0);

  final normalized = _countLineSliceDiff(
    _splitLines(before, normalizeCRLF: true),
    _splitLines(after, normalizeCRLF: true),
    maxEditDistance,
  );
  if (normalized != null &&
      normalized.additions == 0 &&
      normalized.deletions == 0) {
    return _countLineSliceDiff(
      _splitLines(before, normalizeCRLF: false),
      _splitLines(after, normalizeCRLF: false),
      maxEditDistance,
    );
  }
  return normalized;
}

({int oldCount, int newCount})? _parseHunkBounds(String line) {
  final m = RegExp(r'^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@')
      .firstMatch(line);
  if (m == null) return null;
  final oldC = m.group(2) != null ? int.parse(m.group(2)!) : 1;
  final newC = m.group(4) != null ? int.parse(m.group(4)!) : 1;
  return (oldCount: oldC, newCount: newC);
}

({int additions, int deletions}) countToolDiffLines({
  String? patch,
  String? before,
  String? after,
}) {
  if (patch != null && patch.isNotEmpty) {
    final lines = patch.replaceAll('\r\n', '\n').split('\n');
    var additions = 0, deletions = 0, oldRem = 0, newRem = 0;
    var inHunk = false, hasBounds = false, sawMeta = false;
    for (var i = 0; i < lines.length; i++) {
      final line = lines[i];
      if (line.startsWith('*** Add File:') ||
          line.startsWith('*** Delete File:')) {
        inHunk = true;
        hasBounds = false;
        sawMeta = true;
        continue;
      }
      if (line.startsWith('*** ') || line.startsWith('diff --git ')) {
        inHunk = false;
        hasBounds = false;
        sawMeta = true;
        continue;
      }
      if (line.startsWith('@@')) {
        final bounds = _parseHunkBounds(line);
        inHunk = true;
        hasBounds = bounds != null;
        sawMeta = true;
        oldRem = bounds?.oldCount ?? 0;
        newRem = bounds?.newCount ?? 0;
        continue;
      }
      if (inHunk &&
          line.startsWith('--- ') &&
          i + 1 < lines.length &&
          lines[i + 1].startsWith('+++ ')) {
        final canBreak = hasBounds
            ? oldRem <= 0 && newRem <= 0
            : (i + 2 < lines.length && lines[i + 2].startsWith('@@'));
        if (canBreak) {
          inHunk = false;
          hasBounds = false;
        }
      }
      if (!inHunk) {
        if (line.startsWith('--- ') || line.startsWith('+++ ')) {
          sawMeta = true;
          continue;
        }
        if (sawMeta) continue;
        if (line.startsWith('+') && !line.startsWith('+++')) {
          additions++;
        } else if (line.startsWith('-') && !line.startsWith('---')) {
          deletions++;
        }
        continue;
      }
      if (line.startsWith('+')) {
        additions++;
        newRem--;
      } else if (line.startsWith('-')) {
        deletions++;
        oldRem--;
      } else if (line.startsWith(' ') || line.isEmpty) {
        oldRem--;
        newRem--;
      } else if (!line.startsWith(r'\') &&
          hasBounds &&
          oldRem <= 0 &&
          newRem <= 0) {
        inHunk = false;
        hasBounds = false;
      }
    }
    return (additions: additions, deletions: deletions);
  }
  if (before != null && after != null) {
    final exact = countNetTextDiffLines(before, after);
    if (exact != null) return exact;
    final bLines = _splitLines(before, normalizeCRLF: true);
    final aLines = _splitLines(after, normalizeCRLF: true);
    var prefix = 0;
    while (prefix < bLines.length &&
        prefix < aLines.length &&
        bLines[prefix] == aLines[prefix]) {
      prefix++;
    }
    var suffix = 0;
    while (suffix < bLines.length - prefix &&
        suffix < aLines.length - prefix &&
        bLines[bLines.length - 1 - suffix] ==
            aLines[aLines.length - 1 - suffix]) {
      suffix++;
    }
    final adds = aLines.length - prefix - suffix;
    final dels = bLines.length - prefix - suffix;
    return (additions: adds > 0 ? adds : 0, deletions: dels > 0 ? dels : 0);
  }
  if (before == null && after != null && after.isNotEmpty) {
    return (
      additions: _splitLines(after, normalizeCRLF: true).length,
      deletions: 0,
    );
  }
  return (additions: 0, deletions: 0);
}

String cleanUnifiedDiffPath(String raw) {
  var trimmed = raw.split('\t').first.trim();
  if (trimmed.length >= 2 &&
      trimmed.startsWith('"') &&
      trimmed.endsWith('"')) {
    trimmed = trimmed
        .substring(1, trimmed.length - 1)
        .replaceAllMapped(RegExp(r'\\(["\\])'), (m) => m.group(1)!);
  }
  return trimmed.replaceFirst(RegExp(r'^[ab]/'), '');
}

List<HoxiTurnFileChange> parseApplyPatchChanges(String rawPatch) {
  final lines = rawPatch.replaceAll('\r\n', '\n').split('\n');
  final results = <HoxiTurnFileChange>[];

  var currentFile = '';
  var movedFrom = '';
  var currentStatus = 'M';
  var additions = 0, deletions = 0, oldRem = 0, newRem = 0;
  var inHunk = false, hasBounds = false;

  void flush() {
    if (currentFile.isEmpty) return;
    final change = HoxiTurnFileChange(
      path: currentFile,
      worktreeStatus: currentStatus,
      additions: additions,
      deletions: deletions,
      movedFrom: movedFrom.isNotEmpty && movedFrom != currentFile
          ? movedFrom
          : null,
    );
    if (change.hasChange) results.add(change);
    currentFile = '';
    movedFrom = '';
    currentStatus = 'M';
    additions = 0;
    deletions = 0;
    inHunk = false;
    hasBounds = false;
    oldRem = 0;
    newRem = 0;
  }

  for (var i = 0; i < lines.length; i++) {
    final line = lines[i];
    final envMatch =
        RegExp(r'^\*\*\*\s+(Update|Add|Delete)\s+File:\s*(.+)$').firstMatch(line);
    if (envMatch != null) {
      flush();
      final op = envMatch.group(1)!.toLowerCase();
      currentStatus = op == 'add' ? 'A' : (op == 'delete' ? 'D' : 'M');
      currentFile = envMatch.group(2)!.trim();
      inHunk = op != 'update';
      continue;
    }
    final moveMatch = RegExp(r'^\*\*\*\s+Move to:\s*(.+)$').firstMatch(line);
    if (moveMatch != null && currentFile.isNotEmpty) {
      if (movedFrom.isEmpty) movedFrom = currentFile;
      currentFile = moveMatch.group(1)!.trim();
      if (currentStatus == 'M') currentStatus = 'R';
      continue;
    }
    if (line.startsWith('--- ') &&
        i + 1 < lines.length &&
        lines[i + 1].startsWith('+++ ')) {
      final canBreak = !inHunk ||
          (hasBounds
              ? oldRem <= 0 && newRem <= 0
              : (i + 2 < lines.length && lines[i + 2].startsWith('@@')));
      if (canBreak) {
        flush();
        final oldP = lines[i].substring(4).split('\t').first.trim();
        final newP = lines[i + 1].substring(4).split('\t').first.trim();
        currentStatus = oldP == '/dev/null'
            ? 'A'
            : (newP == '/dev/null' ? 'D' : 'M');
        currentFile = cleanUnifiedDiffPath(newP == '/dev/null' ? oldP : newP);
        i++;
        continue;
      }
    }
    if (line.startsWith('diff --git ') || line.startsWith('*** End Patch')) {
      flush();
      continue;
    }
    if (currentFile.isEmpty) continue;
    if (line.startsWith('@@')) {
      final bounds = _parseHunkBounds(line);
      inHunk = true;
      hasBounds = bounds != null;
      oldRem = bounds?.oldCount ?? 0;
      newRem = bounds?.newCount ?? 0;
      continue;
    }
    if (line.startsWith('*** ') || line.startsWith(r'\')) continue;
    if (inHunk) {
      if (line.startsWith('+')) {
        additions++;
        newRem--;
      } else if (line.startsWith('-')) {
        deletions++;
        oldRem--;
      } else if (line.startsWith(' ') || line.isEmpty) {
        oldRem--;
        newRem--;
      }
    }
  }
  flush();
  return results;
}
