/// 目录里的一项。路径都相对工作区根目录，用 / 分隔。
class FileEntry {
  const FileEntry({
    required this.path,
    required this.name,
    required this.dir,
    this.link = false,
    this.gitStatus = '',
    this.ignored = false,
  });

  final String path;
  final String name;
  final bool dir;

  /// 符号链接（指向目录的照样能展开）。旧电脑不给 isSymlink 时当普通文件。
  final bool link;

  /// 电脑端与桌面文件树共用的状态标记，文件夹的汇总也由电脑计算。
  final String gitStatus;
  final bool ignored;

  @override
  bool operator ==(Object other) =>
      other is FileEntry &&
      path == other.path &&
      name == other.name &&
      dir == other.dir &&
      link == other.link &&
      gitStatus == other.gitStatus &&
      ignored == other.ignored;

  @override
  int get hashCode => Object.hash(path, name, dir, link, gitStatus, ignored);
}

/// 工作区文件树快照（已加载目录项与展开状态）。
class FileTreeSnapshot {
  FileTreeSnapshot({
    required Map<String, List<FileEntry>> children,
    required Set<String> open,
  }) : children = {
         for (final e in children.entries) e.key: List.unmodifiable(e.value),
       },
       open = Set.unmodifiable(open),
       entryCount = children.values.fold(0, (n, list) => n + list.length);

  final Map<String, List<FileEntry>> children;
  final Set<String> open;
  final int entryCount;
}

/// 文本文件内容快照。
class FileTextSnapshot {
  const FileTextSnapshot({
    required this.content,
    required this.truncated,
    required this.binary,
  });

  final String content;
  final bool truncated;
  final bool binary;

  /// Dart 字符串为 UTF-16，按每码元 2 字节估算内存占用。
  int get approxBytes => content.length * 2;
}

/// 手机端文件页的轻量内存缓存（按电脑隔离，带严格容量上限与 LRU 淘汰）。
/// 不缓存图片原字节，避免高分辨率图片撑爆移动端内存。
class FileCache {
  static const maxTreeWorktrees = 8;
  static const maxTreeEntries = 10000;
  static const maxDirs = 32;
  static const maxDirEntries = 2000;
  static const maxTextFiles = 20;
  static const maxTextBytes = 3 * 1024 * 1024;
  static const maxSingleTextBytes = 1024 * 1024;

  final _trees = <(String, String), FileTreeSnapshot>{};
  var _treeEntryCount = 0;

  final _dirs = <(String, String, String), List<FileEntry>>{};
  var _dirEntryCount = 0;

  final _texts = <(String, String, String), FileTextSnapshot>{};
  var _textBytes = 0;

  int get treeCount => _trees.length;
  int get treeEntryCount => _treeEntryCount;
  int get dirCount => _dirs.length;
  int get dirEntryCount => _dirEntryCount;
  int get textCount => _texts.length;
  int get textBytes => _textBytes;

  FileTreeSnapshot? getTree(String computer, String worktree) {
    final key = (computer, worktree);
    final hit = _trees.remove(key);
    if (hit == null) return null;
    _trees[key] = hit;
    return hit;
  }

  void putTree(
    String computer,
    String worktree,
    Map<String, List<FileEntry>> children,
    Set<String> open,
  ) {
    final key = (computer, worktree);
    final prev = _trees.remove(key);
    if (prev != null) _treeEntryCount -= prev.entryCount;
    if (children.isEmpty) return;

    var snap = FileTreeSnapshot(children: children, open: open);
    // 单份树超过总条目上限时降级为只缓根目录，防止单一大工作区冲垮预算。
    if (snap.entryCount > maxTreeEntries) {
      final root = children[''];
      if (root == null || root.length > maxTreeEntries) return;
      snap = FileTreeSnapshot(children: {'': root}, open: const {});
    }

    _trees[key] = snap;
    _treeEntryCount += snap.entryCount;
    while (_trees.length > maxTreeWorktrees ||
        _treeEntryCount > maxTreeEntries) {
      final oldest = _trees.keys.first;
      final removed = _trees.remove(oldest);
      if (removed != null) _treeEntryCount -= removed.entryCount;
    }
  }

  List<FileEntry>? getDir(String computer, String worktree, String path) {
    final key = (computer, worktree, path);
    final hit = _dirs.remove(key);
    if (hit == null) return null;
    _dirs[key] = hit;
    return hit;
  }

  void putDir(
    String computer,
    String worktree,
    String path,
    List<FileEntry> entries,
  ) {
    final key = (computer, worktree, path);
    final prev = _dirs.remove(key);
    if (prev != null) _dirEntryCount -= prev.length;
    if (entries.length > maxDirEntries) return;

    final copy = List<FileEntry>.unmodifiable(entries);
    _dirs[key] = copy;
    _dirEntryCount += copy.length;
    while (_dirs.length > maxDirs || _dirEntryCount > maxDirEntries) {
      final oldest = _dirs.keys.first;
      final removed = _dirs.remove(oldest);
      if (removed != null) _dirEntryCount -= removed.length;
    }
  }

  void removeDir(String computer, String worktree, String path) {
    final removed = _dirs.remove((computer, worktree, path));
    if (removed != null) _dirEntryCount -= removed.length;
  }

  FileTextSnapshot? getText(String computer, String worktree, String path) {
    final key = (computer, worktree, path);
    final hit = _texts.remove(key);
    if (hit == null) return null;
    _texts[key] = hit;
    return hit;
  }

  void putText(
    String computer,
    String worktree,
    String path,
    FileTextSnapshot snapshot,
  ) {
    final key = (computer, worktree, path);
    final prev = _texts.remove(key);
    if (prev != null) _textBytes -= prev.approxBytes;
    if (snapshot.approxBytes > maxSingleTextBytes) return;

    _texts[key] = snapshot;
    _textBytes += snapshot.approxBytes;
    while (_texts.length > maxTextFiles || _textBytes > maxTextBytes) {
      final oldest = _texts.keys.first;
      final removed = _texts.remove(oldest);
      if (removed != null) _textBytes -= removed.approxBytes;
    }
  }

  void removeText(String computer, String worktree, String path) {
    final removed = _texts.remove((computer, worktree, path));
    if (removed != null) _textBytes -= removed.approxBytes;
  }

  void clearComputer(String computer) {
    _trees.removeWhere((k, v) {
      if (k.$1 != computer) return false;
      _treeEntryCount -= v.entryCount;
      return true;
    });
    _dirs.removeWhere((k, v) {
      if (k.$1 != computer) return false;
      _dirEntryCount -= v.length;
      return true;
    });
    _texts.removeWhere((k, v) {
      if (k.$1 != computer) return false;
      _textBytes -= v.approxBytes;
      return true;
    });
  }

  void clear() {
    _trees.clear();
    _treeEntryCount = 0;
    _dirs.clear();
    _dirEntryCount = 0;
    _texts.clear();
    _textBytes = 0;
  }
}
