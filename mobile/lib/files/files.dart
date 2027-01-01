import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:math' as math;
import 'dart:typed_data';

import 'package:flutter/foundation.dart' show listEquals;
import 'package:flutter/material.dart';
import 'package:flutter_svg/flutter_svg.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../ui/file_icons.dart';
import '../ui/code.dart';
import '../ui/highlight.dart';
import '../ui/loading.dart';
import '../ui/media_pager.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import '../workspace/models.dart';
import '../workspace/workspace.dart';
import 'file_cache.dart';
import 'file_path.dart';
import 'html_preview.dart';
import 'markdown_doc.dart';
import 'save.dart';
import 'svg_text.dart';
import 'video.dart';
import '../ui/reicon.dart';

export 'file_cache.dart';
export 'file_path.dart';

/// files.readDir 的结果：目录在前，各按名字排。
List<FileEntry> parseDir(String parent, Object? raw) {
  final out = <FileEntry>[];
  if (raw is! List) return out;
  for (final item in raw) {
    if (item is! Map) continue;
    final name = item['name'];
    if (name is! String || name.isEmpty) continue;
    out.add(
      FileEntry(
        path: parent.isEmpty
            ? name
            : parent == '/'
            ? '/$name'
            : '$parent/$name',
        name: name,
        dir: item['isDirectory'] == true,
        link: item['isSymlink'] == true,
        gitStatus: switch (item['gitStatus']) {
          'M' || 'A' || '?' || 'U' => item['gitStatus'] as String,
          _ => '',
        },
        ignored: item['ignored'] == true,
      ),
    );
  }
  out.sort((a, b) {
    if (a.dir != b.dir) return a.dir ? -1 : 1;
    return a.name.toLowerCase().compareTo(b.name.toLowerCase());
  });
  return out;
}

// 文件树每层缩进，照桌面端文件树
const _treeIndent = 18.0;

// 行首展开箭头占的宽，和箭头图标一样大
const _arrowBox = Ic.medium;

const _imageExts = {'png', 'jpg', 'jpeg', 'gif', 'webp', 'bmp', 'ico'};
const _binaryExts = {
  'avif', 'heic', 'mp3', 'pdf', 'zip', 'gz', 'tar', 'dmg', //
  'woff', 'woff2', 'ttf', 'otf', 'so', 'dylib', 'a', 'o', 'class', 'jar',
};

String _ext(String path) {
  final dot = path.lastIndexOf('.');
  final slash = path.lastIndexOf('/');
  return dot > slash ? path.substring(dot + 1).toLowerCase() : '';
}

/// 手机上能看的图片和视频：文件树里点开时和同目录的其他图片、视频一起左右翻。
bool isMediaPath(String path) {
  final ext = _ext(path);
  return _imageExts.contains(ext) || videoExts.contains(ext);
}

/// 单独打开的文件页（会话页、终端页顶栏的文件按钮）。工作区详情页里用的是不带顶栏的 FilesPane。
class FilesScreen extends StatelessWidget {
  const FilesScreen({
    super.key,
    required this.model,
    required this.worktree,
    required this.title,
  });

  final PosseAppModel model;
  final String worktree;
  final String title;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return Scaffold(
      appBar: AppBar(
        titleSpacing: 0,
        title: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text(context.l10n.filesTitle),
            Text(
              title,
              overflow: TextOverflow.ellipsis,
              style: mono(
                Fs.small,
                color: c.muted,
              ).copyWith(fontWeight: Fw.body),
            ),
          ],
        ),
      ),
      // 工作区页里搜索框贴着分段下面的 12，单独打开时离顶栏留一点
      body: SideSafe(
        child: Padding(
          padding: const EdgeInsets.only(top: 4),
          child: FilesPane(model: model, worktree: worktree),
        ),
      ),
    );
  }
}

/// 把工作区里的文件下到手机（带进度），存到 [to]（不给时按格式定）。
Future<void> _download(
  BuildContext context,
  PosseAppModel model,
  String worktree,
  String path, {
  SaveTo? to,
}) async {
  final rpc = model.rpc;
  if (rpc == null) {
    ScaffoldMessenger.of(context)
        .showSnackBar(SnackBar(content: Text(context.l10n.errorNotConnected)));
    return;
  }
  await downloadAndSave(
    context,
    name: path,
    to: to,
    fetch: (cancelled, onProgress) => fetchFile(
      rpc,
      worktree: worktree,
      path: path,
      cancelled: cancelled,
      onProgress: onProgress,
    ),
  );
}

/// 工作区的文件：照桌面端文件栏的树，目录点一下就地展开，文件点开看内容、长按存到手机，顶上可以按路径找。只读。
class FilesPane extends StatefulWidget {
  const FilesPane({
    super.key,
    required this.model,
    required this.worktree,
    this.active = true,
  });

  final PosseAppModel model;
  final String worktree;
  final bool active;

  @override
  State<FilesPane> createState() => _FilesPaneState();
}

class _FilesPaneState extends State<FilesPane> {
  final _children = <String, List<FileEntry>>{};
  final _open = <String>{};
  final _loading = <String>{};
  String? _error;
  String? _gitError;

  /// 读失败的子目录和报错：在它下面占一行，点一下重读。不记下来的话展开后什么都没有，看着像空文件夹
  final _failed = <String, String>{};

  Timer? _poll;
  PhoneRpc? _rpc;
  String? _computer;
  bool _treeSupported = true;
  bool _polling = false;
  int _generation = 0;
  int _requestSeq = 0;
  final _inFlightDirs = <String>{};
  final _dirAppliedSeq = <String, int>{};

  final _searchQuery = TextEditingController();
  Timer? _searchDebounce;
  List<String> _searchResults = const [];
  String _searchResultQuery = '';
  var _searchSeq = 0;
  var _searchLoading = false;
  var _searchDone = false;
  String? _searchError;

  String get _computerKey => _computer ?? '';

  void _restoreFromCache() {
    _children.clear();
    _open.clear();
    _failed.clear();
    _error = null;
    _gitError = null;
    final snap = widget.model.fileCache.getTree(_computerKey, widget.worktree);
    if (snap == null) return;
    for (final entry in snap.children.entries) {
      _children[entry.key] = List.of(entry.value);
    }
    _open.addAll(snap.open);
  }

  void _saveToCache() {
    if (_children.isEmpty) return;
    widget.model.fileCache.putTree(
      _computerKey,
      widget.worktree,
      _children,
      _open,
    );
  }

  @override
  void initState() {
    super.initState();
    _rpc = widget.model.rpc;
    _computer = widget.model.activeId;
    widget.model.addListener(_onModel);
    _restoreFromCache();
    if (widget.active) {
      if (_children.isEmpty) {
        _loading.add('');
        WidgetsBinding.instance.addPostFrameCallback((_) {
          if (mounted && widget.active) _load('');
        });
      } else {
        // 命中缓存时首帧直接展示上次目录树，随后后台静默刷新可见目录。
        WidgetsBinding.instance.addPostFrameCallback((_) {
          if (mounted && widget.active) {
            _loadDirs(_visibleDirs(), quiet: true);
          }
        });
      }
    }
    _poll = Timer.periodic(const Duration(seconds: 3), (_) => _tick());
  }

  @override
  void didUpdateWidget(FilesPane old) {
    super.didUpdateWidget(old);
    if (!identical(old.model, widget.model)) {
      old.model.removeListener(_onModel);
      widget.model.addListener(_onModel);
    }
    if (old.worktree != widget.worktree ||
        !identical(old.model, widget.model)) {
      _reset(clear: true);
    } else if (widget.active && !old.active) {
      _tick();
    }
  }

  @override
  void dispose() {
    widget.model.removeListener(_onModel);
    _poll?.cancel();
    _searchDebounce?.cancel();
    _searchQuery.dispose();
    super.dispose();
  }

  void _onModel() {
    if (identical(_rpc, widget.model.rpc) &&
        _computer == widget.model.activeId) {
      return;
    }
    _reset(clear: _computer != widget.model.activeId);
  }

  void _reset({required bool clear}) {
    _generation++;
    _rpc = widget.model.rpc;
    _computer = widget.model.activeId;
    _treeSupported = true;
    _polling = false;
    _inFlightDirs.clear();
    _dirAppliedSeq.clear();
    _searchDebounce?.cancel();
    _searchSeq++;
    setState(() {
      _loading.clear();
      if (clear) {
        _restoreFromCache();
        _searchQuery.clear();
        _searchResults = const [];
        _searchResultQuery = '';
        _searchLoading = false;
        _searchDone = false;
        _searchError = null;
      }
    });
    if (!clear && _searchQuery.text.trim().isNotEmpty) {
      unawaited(_runSearch(_searchQuery.text));
    }
    _tick();
  }

  List<String> _visibleDirs() => [
    '',
    for (final (entry, _, _) in _rows())
      if (entry != null && entry.dir && _open.contains(entry.path)) entry.path,
  ];

  void _tick() {
    if (!mounted ||
        !widget.active ||
        appAway ||
        _polling ||
        widget.model.rpc == null) {
      return;
    }
    if (!(ModalRoute.of(context)?.isCurrent ?? true)) return;
    if (_children.isEmpty) {
      if (_inFlightDirs.contains('')) return;
      _load('');
      return;
    }
    _loadDirs(_visibleDirs(), quiet: true);
  }

  Future<void> _load(String dir) => _loadDirs([dir]);

  Future<Map<String, Object?>> _readDirs(
    PhoneRpc rpc,
    String worktree,
    List<String> dirs,
    bool Function() canRead,
  ) async {
    final result = <String, Object?>{};
    if (_treeSupported) {
      try {
        var pending = dirs;
        while (pending.isNotEmpty && canRead()) {
          final response = await rpc.call('files.tree', {
            'worktree': worktree,
            'directories': pending,
          });
          if (!canRead()) return result;
          final snapshots = (response['directories'] as Map)
              .cast<String, Object?>();
          for (final entry in snapshots.entries) {
            result[entry.key] = {
              ...entry.value as Map,
              if (response['gitError'] case final String error)
                'gitError': error,
            };
          }
          final remaining = response['remaining'];
          if (remaining is! List) break;
          // 只续读本批还没返回的目录，防止异常响应让轮询永不结束。
          final next = remaining
              .whereType<String>()
              .toSet()
              .where(
                (dir) => pending.contains(dir) && !snapshots.containsKey(dir),
              )
              .toList();
          if (next.length >= pending.length) break;
          pending = next;
        }
        return result;
      } on RpcException catch (error) {
        if (!error.missingMethod) rethrow;
        // 旧电脑仍能浏览文件，重连后重新探测新版接口。
        if (canRead()) _treeSupported = false;
      }
    }
    for (final dir in dirs) {
      if (!canRead()) break;
      try {
        final response = await rpc.call('files.readDir', {
          'worktree': worktree,
          'relativePath': dir,
        });
        result[dir] = {'entries': response['value']};
      } catch (error) {
        if (!mounted) rethrow;
        result[dir] = {'error': friendlyError(error, context.l10n)};
      }
    }
    return result;
  }

  Future<void> _loadDirs(List<String> dirs, {bool quiet = false}) async {
    final targetDirs = quiet
        ? dirs
        : [
            for (final d in dirs)
              if (!_inFlightDirs.contains(d)) d,
          ];
    if (targetDirs.isEmpty) return;
    if (quiet && _polling) return;

    final rpc = widget.model.rpc;
    if (rpc == null) {
      if (_children.isEmpty) {
        setState(() {
          _loading.removeAll(targetDirs);
          _error = context.l10n.errorNotConnected;
        });
      }
      return;
    }
    final generation = _generation;
    final seq = ++_requestSeq;
    final worktree = widget.worktree;
    bool current() =>
        mounted &&
        generation == _generation &&
        identical(rpc, widget.model.rpc) &&
        widget.worktree == worktree;
    bool canRead() =>
        current() &&
        widget.active &&
        !appAway &&
        (ModalRoute.of(context)?.isCurrent ?? true);
    if (quiet) {
      _polling = true;
    } else {
      _inFlightDirs.addAll(targetDirs);
      setState(() => _loading.addAll(targetDirs));
    }
    try {
      // 请求只包含当前展开可见的目录，分批遵守电脑端的上限。
      final snapshots = <String, Object?>{};
      for (var i = 0; i < targetDirs.length; i += 256) {
        if (!canRead()) return;
        snapshots.addAll(
          await _readDirs(
            rpc,
            worktree,
            targetDirs.sublist(i, math.min(i + 256, targetDirs.length)),
            canRead,
          ),
        );
        if (!current()) return;
      }
      if (!mounted) return;
      if (!quiet) await routeSettled(context);
      if (!canRead()) return;
      String? gitError;
      for (final snapshot in snapshots.values) {
        if (snapshot is Map && snapshot['gitError'] is String) {
          gitError = snapshot['gitError'] as String;
          if (gitError.isNotEmpty) break;
        }
      }
      var changed = _gitError != gitError;
      _gitError = gitError;
      var updatedTree = false;
      for (final dir in targetDirs) {
        // 丢弃比已生效结果更早发起的旧回复，防止并发展开与后台轮询互相覆写。
        if (seq < (_dirAppliedSeq[dir] ?? 0)) continue;
        final snapshot = snapshots[dir];
        if (snapshot is! Map) continue;
        _dirAppliedSeq[dir] = seq;
        final error = snapshot['error'];
        if (error is String && error.isNotEmpty) {
          if (dir.isEmpty) {
            changed = changed || _error != error;
            _error = error;
          } else {
            changed = changed || _failed[dir] != error;
            _failed[dir] = error;
          }
          continue;
        }
        var entries = parseDir(dir, snapshot['entries']);
        if (snapshot['gitError'] is String) {
          final previous = {
            for (final entry in _children[dir] ?? const <FileEntry>[])
              entry.path: entry,
          };
          entries = [
            for (final entry in entries)
              FileEntry(
                path: entry.path,
                name: entry.name,
                dir: entry.dir,
                link: entry.link,
                gitStatus: previous[entry.path]?.gitStatus ?? '',
                ignored: previous[entry.path]?.ignored ?? false,
              ),
          ];
        }
        if (!listEquals(_children[dir], entries)) {
          _children[dir] = entries;
          changed = true;
          updatedTree = true;
        }
        if (_failed.remove(dir) != null) changed = true;
        if (dir.isEmpty && _error != null) {
          _error = null;
          changed = true;
        }
      }
      if (updatedTree) _saveToCache();
      if (changed) setState(() {});
    } catch (error) {
      if (!mounted || !current()) return;
      // 已显示的树和颜色在断线、Git 读取失败时保留，下一次可见轮询重试。
      if (!quiet) {
        final text = friendlyError(error, context.l10n);
        setState(() {
          for (final dir in targetDirs) {
            if (seq < (_dirAppliedSeq[dir] ?? 0)) continue;
            if (dir.isEmpty) {
              _error = text;
            } else {
              _failed[dir] = text;
            }
          }
        });
      }
    } finally {
      if (current()) {
        if (quiet) {
          _polling = false;
        } else {
          _inFlightDirs.removeAll(targetDirs);
          setState(() => _loading.removeAll(targetDirs));
        }
      }
    }
  }

  void _toggle(FileEntry e) {
    final opened = !_open.contains(e.path);
    setState(() {
      if (opened) {
        _open.add(e.path);
      } else {
        _open.remove(e.path);
      }
    });
    _saveToCache();
    if (!opened) return;
    if (_children.containsKey(e.path)) {
      if (!_polling) {
        unawaited(_loadDirs([e.path], quiet: true));
      }
    } else {
      unawaited(_load(e.path));
    }
  }

  void _openFile(String path) {
    final slash = path.lastIndexOf('/');
    final dir = slash < 0 ? '' : path.substring(0, slash);
    // 搜索结果的目录可能还没读过，那就只看这一个
    final siblings = isMediaPath(path)
        ? [
            for (final e in _children[dir] ?? const <FileEntry>[])
              if (!e.dir && isMediaPath(e.path)) e.path,
          ]
        : const <String>[];
    Navigator.of(context).push(
      MaterialPageRoute<void>(
        builder: (_) => FileViewer(
          model: widget.model,
          worktree: widget.worktree,
          path: path,
          siblings: siblings,
        ),
      ),
    );
  }

  void _onSearchChanged(String text) {
    _searchDebounce?.cancel();
    // 输入变化立即令上一轮在途请求失效，避免防抖窗口内旧回复抢写列表
    _searchSeq++;
    final q = text.trim();
    if (q.isEmpty) {
      _clearSearch();
      return;
    }
    setState(() {
      if (_searchResultQuery != q) {
        _searchResults = const [];
        _searchResultQuery = '';
      }
      _searchLoading = false;
      _searchDone = false;
      _searchError = null;
    });
    _searchDebounce = Timer(
      const Duration(milliseconds: 200),
      () => unawaited(_runSearch(text)),
    );
  }

  void _clearSearch() {
    _searchDebounce?.cancel();
    _searchSeq++;
    if (_searchQuery.text.isNotEmpty) _searchQuery.clear();
    setState(() {
      _searchResults = const [];
      _searchResultQuery = '';
      _searchLoading = false;
      _searchDone = false;
      _searchError = null;
    });
  }

  Future<void> _runSearch(String text) async {
    final q = text.trim();
    final seq = ++_searchSeq;
    if (q.isEmpty) {
      _clearSearch();
      return;
    }
    final rpc = widget.model.rpc;
    if (rpc == null) {
      setState(() {
        _searchResults = const [];
        _searchResultQuery = '';
        _searchLoading = false;
        _searchDone = false;
        _searchError = context.l10n.errorNotConnected;
      });
      return;
    }
    setState(() {
      if (_searchResultQuery != q) {
        _searchResults = const [];
        _searchResultQuery = '';
      }
      _searchLoading = true;
      _searchError = null;
    });
    try {
      final res = await rpc.call('files.searchPaths', {
        'worktree': widget.worktree,
        'query': q,
        'limit': 32,
      });
      if (!mounted || seq != _searchSeq) return;
      final files = res['files'];
      setState(() {
        _searchResults = [
          if (files is List)
            for (final f in files)
              if (f is Map && f['relativePath'] is String)
                f['relativePath'] as String,
        ];
        _searchResultQuery = q;
        _searchLoading = false;
        _searchDone = true;
        _searchError = null;
      });
    } catch (e) {
      if (!mounted || seq != _searchSeq) return;
      setState(() {
        _searchResults = const [];
        _searchResultQuery = '';
        _searchLoading = false;
        _searchDone = false;
        _searchError = friendlyError(e, context.l10n);
      });
    }
  }

  /// 展开的树按显示顺序摊平成行。读失败的目录下面是一行报错（项为空，第三项是那个目录）。
  List<(FileEntry?, int, String)> _rows() {
    final out = <(FileEntry?, int, String)>[];
    void walk(String dir, int depth) {
      for (final e in _children[dir] ?? const <FileEntry>[]) {
        out.add((e, depth, e.path));
        if (!e.dir || !_open.contains(e.path)) continue;
        if (_failed.containsKey(e.path) && !_loading.contains(e.path)) {
          out.add((null, depth + 1, e.path));
        }
        walk(e.path, depth + 1);
      }
    }

    walk('', 0);
    return out;
  }

  Widget _searchBody(PosseColors c) {
    final pageContext = context;
    final computerId = _computer;
    final worktree = widget.worktree;
    final rpc = widget.model.rpc;
    if (_searchError != null) {
      return EmptyState(
        icon: Reicons.cloudOff,
        text: _searchError!,
        error: true,
        action: TextButton(
          onPressed: () => unawaited(_runSearch(_searchQuery.text)),
          child: Text(pageContext.l10n.commonRetry),
        ),
      );
    }
    if (_searchLoading && _searchResults.isEmpty) {
      return const Center(child: PosseLoader());
    }
    if (_searchDone && _searchResults.isEmpty) {
      return EmptyState(
        icon: Reicons.searchOff,
        text: pageContext.l10n.historyNoResults,
      );
    }
    return CustomScrollView(
      keyboardDismissBehavior: ScrollViewKeyboardDismissBehavior.onDrag,
      physics: const BouncingScrollPhysics(
        parent: AlwaysScrollableScrollPhysics(),
      ),
      slivers: [
        const SliverToBoxAdapter(child: SizedBox(height: 4)),
        SliverSection(
          inset: 14 + Ic.medium + 12,
          itemCount: _searchResults.length,
          itemBuilder: (itemContext, i) {
            final path = _searchResults[i];
            final slash = path.lastIndexOf('/');
            return RowTile(
              chevron: false,
              leading: FileIconView(path, size: Ic.medium),
              title: Text(slash < 0 ? path : path.substring(slash + 1)),
              subtitle: slash < 0
                  ? null
                  : Text(
                      path.substring(0, slash),
                      style: mono(Fs.small, color: c.muted),
                    ),
              onTap: () => _openFile(path),
              onLongPress: () => showSaveSheet(
                pageContext,
                to: saveTarget(path),
                onSave: (to) async {
                  // 结果行可能已因刷新卸载，确认时核对页面仍在当前电脑与工作区
                  if (!mounted ||
                      _computer != computerId ||
                      widget.worktree != worktree ||
                      !identical(widget.model.rpc, rpc)) {
                    return;
                  }
                  await _download(
                    pageContext,
                    widget.model,
                    worktree,
                    path,
                    to: to,
                  );
                },
              ),
            );
          },
        ),
        const SliverToBoxAdapter(child: SizedBox(height: 24)),
      ],
    );
  }

  Widget _treeBody(PosseColors c, List<(FileEntry?, int, String)> rows) {
    if (_error != null && rows.isEmpty) {
      return EmptyState(
        icon: Reicons.cloudOff,
        text: _error!,
        error: true,
        action: TextButton(
          onPressed: () => _load(''),
          child: Text(context.l10n.commonRetry),
        ),
      );
    }
    if (rows.isEmpty) {
      return _loading.contains('')
          ? const Center(child: PosseLoader())
          : EmptyState(
              icon: Reicons.folderOpen,
              text: context.l10n.filesEmptyFolder,
            );
    }
    return Column(
      children: [
        if (_gitError case final error?)
          Padding(
            padding: const EdgeInsets.fromLTRB(16, 0, 16, 8),
            child: Text(error, style: TextStyle(color: c.danger)),
          ),
        Expanded(
          child: ListView.builder(
            keyboardDismissBehavior: ScrollViewKeyboardDismissBehavior.onDrag,
            padding: const EdgeInsets.only(bottom: 32),
            itemCount: rows.length,
            itemBuilder: (context, i) {
              final (e, depth, dir) = rows[i];
              return e == null ? _failedRow(c, dir, depth) : _row(c, e, depth);
            },
          ),
        ),
      ],
    );
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final rows = _rows();
    final searching = _searchQuery.text.trim().isNotEmpty;
    return Column(
      children: [
        Padding(
          padding: const EdgeInsets.fromLTRB(16, 0, 16, 8),
          child: PosseSearchField(
            controller: _searchQuery,
            hintText: context.l10n.filesFindButton,
            loading: searching && _searchLoading && _searchResults.isNotEmpty,
            onChanged: _onSearchChanged,
            onSubmitted: (text) {
              _searchDebounce?.cancel();
              unawaited(_runSearch(text));
            },
            onClear: _clearSearch,
          ),
        ),
        Expanded(child: searching ? _searchBody(c) : _treeBody(c, rows)),
      ],
    );
  }

  Widget _failedRow(PosseColors c, String dir, int depth) {
    return InkWell(
      onTap: () => _load(dir),
      child: Padding(
        padding: EdgeInsets.fromLTRB(
          12 + depth * _treeIndent + _arrowBox + 4,
          0,
          12,
          0,
        ),
        child: SizedBox(
          height: 40,
          child: Row(
            children: [
              ReiconView(
                Reicons.error,
                size: Ic.medium,
                color: c.danger,
              ),
              const SizedBox(width: 10),
              Expanded(
                child: Text(
                  _failed[dir] ?? '',
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(fontSize: Fs.body, color: c.danger),
                ),
              ),
              const SizedBox(width: 8),
              Text(
                context.l10n.commonRetry,
                style: TextStyle(fontSize: Fs.body, color: c.accent),
              ),
            ],
          ),
        ),
      ),
    );
  }

  Widget _row(PosseColors c, FileEntry e, int depth) {
    final open = _open.contains(e.path);
    final color = e.ignored
        ? c.muted
        : switch (e.gitStatus) {
            'A' => c.sage,
            '?' => c.gitUntracked,
            'U' => c.gitDanger,
            'M' => c.sky,
            _ => c.text,
          };
    return Opacity(
      opacity: e.ignored ? 0.7 : 1,
      child: InkWell(
        onTap: () => e.dir ? _toggle(e) : _openFile(e.path),
        highlightColor: e.dir ? null : Colors.transparent,
        splashColor: e.dir ? null : Colors.transparent,
        onLongPress: e.dir
            ? null
            : () => showSaveSheet(
                context,
                to: saveTarget(e.path),
                onSave: (to) => _download(
                  context,
                  widget.model,
                  widget.worktree,
                  e.path,
                  to: to,
                ),
              ),
        child: Padding(
          padding: EdgeInsets.fromLTRB(12 + depth * _treeIndent, 0, 12, 0),
          child: SizedBox(
            height: 40,
            child: Row(
              children: [
                SizedBox(
                  width: _arrowBox,
                  child: e.dir
                      ? (_loading.contains(e.path)
                            ? const HexSpinner(size: Ic.glyph)
                            : AnimatedRotation(
                                turns: open ? 0.25 : 0,
                                duration: const Duration(milliseconds: 150),
                                child: ReiconView(
                                  Reicons.chevronRight,
                                  size: Ic.medium,
                                  color: c.faint,
                                ),
                              ))
                      : null,
                ),
                const SizedBox(width: 4),
                // 照桌面文件树：按类型的图标，Xcode 的包目录也换成各自的图标
                FileIconView(
                  e.name,
                  size: Ic.medium,
                  dir: e.dir,
                  link: e.link,
                ),
                const SizedBox(width: 10),
                Expanded(
                  child: Text(
                    e.name,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(fontSize: Fs.body, color: color),
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}

/// 只读看一个文件；如果目标其实是目录（例如从终端或 Markdown 点进来的文件夹链接），
/// 自动无缝切换为该目录的文件列表视图，避免报错「这不是文件」。
class FileViewer extends StatefulWidget {
  const FileViewer({
    super.key,
    required this.model,
    required this.worktree,
    required this.path,
    this.siblings = const [],
  });

  final PosseAppModel model;
  final String worktree;
  final String path;

  /// 同一目录里的图片和视频（含 [path]），按文件树的顺序：打开的是图片或视频时左右滑切换。
  /// 空的或不含 [path] 时只看这一个。
  final List<String> siblings;

  @override
  State<FileViewer> createState() => _FileViewerState();
}

class _FileViewerState extends State<FileViewer> {
  String? _text;
  String? _fullHtml;
  var _loadingFullHtml = false;
  var _binary = false;
  var _truncated = false;
  var _isDirectory = false;
  String? _error;
  var _source = false;

  /// 左右翻的图片和视频，和当前看的是第几个。
  late final List<String> _pages = widget.siblings.contains(widget.path)
      ? widget.siblings
      : [widget.path];
  late var _index = _pages.indexOf(widget.path);

  /// 取到手机上的图片和下好的视频，按路径记：顶栏的存到手机用，翻回来还在。
  final _images = <String, Uint8List>{};
  final _videos = <String, File>{};

  String get _path => _pages[_index];

  bool get _markdown => {'md', 'markdown'}.contains(_ext(widget.path));
  bool get _html => {'html', 'htm'}.contains(_ext(widget.path));
  bool get _svg => _ext(widget.path) == 'svg';
  // 超过 512 KB 的 HTML 按完整内容拉取再交由 WebView 预览；超大 SVG 不送入 flutter_svg 解析器以免闪红错或卡顿。
  bool get _needsFullPreviewText => _html;
  bool get _previewable => _markdown || _html || _svg;

  String get _computerKey => widget.model.activeId ?? '';

  @override
  void initState() {
    super.initState();
    final isRootDir = widget.path == '/' || widget.path == '~';
    final ext = _ext(widget.path);
    if (!isRootDir && !isMediaPath(widget.path) && !_binaryExts.contains(ext)) {
      final cached = widget.model.fileCache.getText(
        _computerKey,
        widget.worktree,
        widget.path,
      );
      if (cached != null) {
        _text = cached.content;
        _truncated = cached.truncated;
        _binary = cached.binary;
        final rpc = widget.model.rpc;
        if (_needsFullPreviewText && _truncated && !_binary && rpc != null) {
          unawaited(_loadFullHtml(rpc));
        }
        unawaited(_load(quiet: true));
        return;
      }
    }
    unawaited(_load());
  }

  Future<void> _load({bool quiet = false}) async {
    final rpc = widget.model.rpc;
    if (rpc == null) {
      if (!quiet || _text == null) {
        // initState 同步阶段不可访问 context.l10n（dependOnInheritedWidget），延后到微任务等挂载完成。
        await Future<void>.microtask(() {});
        if (!mounted || widget.model.rpc != null) return;
        setState(() => _error = context.l10n.errorNotConnected);
      }
      return;
    }
    if (widget.path == '/' || widget.path == '~') {
      setState(() => _isDirectory = true);
      return;
    }
    final ext = _ext(widget.path);
    // 图片和视频由翻页里的每一页自己取
    if (isMediaPath(widget.path)) return;
    try {
      if (_binaryExts.contains(ext)) {
        setState(() => _binary = true);
        return;
      }
      final res = await rpc.call(
        'files.read',
        fileRpcParams(widget.worktree, widget.path),
      );
      if (!mounted) return;
      if (!quiet) await routeSettled(context);
      if (!mounted) return;
      final content = res['content'] as String? ?? '';
      final truncated = res['truncated'] == true;
      final binary = content.contains('\u0000');
      widget.model.fileCache.putText(
        _computerKey,
        widget.worktree,
        widget.path,
        FileTextSnapshot(
          content: content,
          truncated: truncated,
          binary: binary,
        ),
      );
      final changed =
          _binary != binary ||
          _text != content ||
          _truncated != truncated ||
          _error != null;
      if (changed) {
        setState(() {
          // 读到 NUL 字节当二进制，不硬画乱码
          _binary = binary;
          _text = content;
          _truncated = truncated;
          _error = null;
          if (_needsFullPreviewText && !truncated) _fullHtml = null;
        });
      }
      // 超过 512 KB 的 HTML 按完整内容拉取再预览，避免截断导致内容残缺
      if (_needsFullPreviewText &&
          truncated &&
          !binary &&
          (changed || (_fullHtml == null && !_loadingFullHtml))) {
        unawaited(_loadFullHtml(rpc));
      }
    } on RpcException catch (error) {
      if (!mounted) return;
      if (error.code == 'not_a_file') {
        widget.model.fileCache.removeText(
          _computerKey,
          widget.worktree,
          widget.path,
        );
        setState(() => _isDirectory = true);
        return;
      }
      if (error.code == 'not_found') {
        widget.model.fileCache.removeText(
          _computerKey,
          widget.worktree,
          widget.path,
        );
        setState(() => _error = friendlyError(error, context.l10n));
        return;
      }
      if (!quiet || _text == null) {
        setState(() => _error = friendlyError(error, context.l10n));
      }
    } catch (error) {
      if (mounted && (!quiet || _text == null)) {
        setState(() => _error = friendlyError(error, context.l10n));
      }
    }
  }

  Future<void> _loadFullHtml(PhoneRpc rpc) async {
    _loadingFullHtml = true;
    try {
      final file = await fetchFile(
        rpc,
        worktree: widget.worktree,
        path: widget.path,
        cancelled: () => !mounted,
        onProgress: (_, _) {},
      );
      if (!mounted) return;
      final full = utf8.decode(await file.readAsBytes(), allowMalformed: true);
      if (!mounted) return;
      setState(() => _fullHtml = full);
    } catch (_) {
      // 完整拉取失败时保留已有的截断文本与提示条
    } finally {
      _loadingFullHtml = false;
    }
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return Scaffold(
      appBar: AppBar(
        titleSpacing: 0,
        title: FilePathTitle(_path),
        actions: [
          if (!_isDirectory && _previewable && _text != null && !_binary)
            TextButton(
              style: TextButton.styleFrom(
                backgroundColor: Colors.transparent,
                foregroundColor: c.accent,
              ),
              onPressed: () => setState(() => _source = !_source),
              child: Text(
                _source ? context.l10n.filesPreview : context.l10n.filesSource,
              ),
            ),
          if (!_isDirectory) ...[
            _saveButton(),
            const SizedBox(width: 4),
          ],
        ],
      ),
      body: SideSafe(child: _body(c)),
    );
  }

  /// 存到手机：图片用已经取来的那份，视频等下完，其他文件现下。
  Widget _saveButton() {
    final path = _path;
    final to = saveTarget(path);
    final isVideo = videoExts.contains(_ext(path));
    final video = _videos[path];
    final image = _images[path];
    return Builder(
      builder: (button) => IconButton(
        tooltip: saveLabel(context.l10n, to),
        icon: ReiconView(saveIcon(to)),
        onPressed: isVideo && video == null
            ? null
            : () => video != null
                  ? saveToPhone(button, video, path)
                  : image != null
                  ? saveBytesToPhone(button, image, path)
                  : _download(button, widget.model, widget.worktree, path),
      ),
    );
  }

  Widget _body(PosseColors c) {
    if (_isDirectory) {
      return _DirectoryBody(
        model: widget.model,
        worktree: widget.worktree,
        path: widget.path,
      );
    }
    if (_error != null) {
      return EmptyState(
        icon: Reicons.error,
        text: _error!,
        error: true,
      );
    }
    final rpc = widget.model.rpc;
    if (isMediaPath(widget.path) && rpc != null) {
      return MediaPager(
        count: _pages.length,
        initialIndex: _index,
        onChanged: (i) => setState(() => _index = i),
        builder: (context, i) {
          final path = _pages[i];
          if (videoExts.contains(_ext(path))) {
            return VideoView.file(
              key: ValueKey(path),
              rpc: rpc,
              worktree: widget.worktree,
              path: path,
              onReady: (file) {
                if (mounted) setState(() => _videos[path] = file);
              },
            );
          }
          return _ImageFile(
            key: ValueKey(path),
            rpc: rpc,
            worktree: widget.worktree,
            path: path,
            onReady: (bytes) {
              if (mounted) setState(() => _images[path] = bytes);
            },
            onDirectory: _pages.length == 1
                ? () {
                    if (mounted) setState(() => _isDirectory = true);
                  }
                : null,
          );
        },
      );
    }
    if (_binary) {
      return EmptyState(
        icon: Reicons.file,
        text: context.l10n.filesBinary,
      );
    }
    final text = _text;
    if (text == null) return const Center(child: PosseLoader());
    final notice = _truncated ? CodeNotice(context.l10n.filesTruncated) : null;
    if (_html && !_source) {
      return Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          if (_fullHtml == null) ?notice,
          Expanded(
            child: HtmlPreviewView(
              key: ValueKey(widget.path),
              html: _fullHtml ?? text,
              backgroundColor: c.canvas,
            ),
          ),
        ],
      );
    }
    if (_svg && !_source) {
      if (_truncated) {
        return EmptyState(
          key: const Key('files-svg-too-large'),
          icon: Reicons.image,
          text: context.l10n.filesSvgTooLarge,
        );
      }
      return _SvgPreview(
        key: ValueKey(widget.path),
        source: text,
      );
    }
    if (_markdown && !_source) {
      return SelectionArea(
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            ?notice,
            Expanded(
              child: MarkdownDoc(
                data: text,
                model: widget.model,
                worktree: widget.worktree,
                path: widget.path,
                openFile: (path) => Navigator.of(context).push(
                  MaterialPageRoute<void>(
                    builder: (_) => FileViewer(
                      model: widget.model,
                      worktree: widget.worktree,
                      path: path,
                    ),
                  ),
                ),
              ),
            ),
          ],
        ),
      );
    }
    return _CodeView(
      text: text,
      language: languageForPath(widget.path),
      notice: notice,
    );
  }
}

/// 独立目录浏览页：以目标目录为根展示子项，可继续进入子目录、点开文件预览（同目录媒体支持左右翻看）或长按保存。
class DirectoryViewer extends StatelessWidget {
  const DirectoryViewer({
    super.key,
    required this.model,
    required this.worktree,
    required this.path,
  });

  final PosseAppModel model;
  final String worktree;
  final String path;

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(
        titleSpacing: 0,
        title: FilePathTitle(path),
      ),
      body: SideSafe(
        child: _DirectoryBody(model: model, worktree: worktree, path: path),
      ),
    );
  }
}

/// 列出指定目录的直接子项（支持工作区内相对路径与工作区外绝对路径）。
class _DirectoryBody extends StatefulWidget {
  const _DirectoryBody({
    required this.model,
    required this.worktree,
    required this.path,
  });

  final PosseAppModel model;
  final String worktree;
  final String path;

  @override
  State<_DirectoryBody> createState() => _DirectoryBodyState();
}

class _DirectoryBodyState extends State<_DirectoryBody> {
  List<FileEntry>? _entries;
  String? _error;

  String get _computerKey => widget.model.activeId ?? '';

  @override
  void initState() {
    super.initState();
    final cached = widget.model.fileCache.getDir(
      _computerKey,
      widget.worktree,
      widget.path,
    );
    if (cached != null) {
      _entries = List.of(cached);
      unawaited(_load(quiet: true));
    } else {
      unawaited(_load());
    }
  }

  Future<void> _load({bool quiet = false}) async {
    final rpc = widget.model.rpc;
    if (rpc == null) {
      if (!quiet || _entries == null) {
        // initState 同步阶段不可访问 context.l10n（dependOnInheritedWidget），延后到微任务等挂载完成。
        await Future<void>.microtask(() {});
        if (!mounted || widget.model.rpc != null) return;
        setState(() => _error = context.l10n.errorNotConnected);
      }
      return;
    }
    if (!quiet) setState(() => _error = null);
    try {
      final res = await rpc.call(
        'files.readDir',
        fileRpcParams(widget.worktree, widget.path),
      );
      if (!mounted) return;
      if (!quiet) await routeSettled(context);
      if (!mounted) return;
      final entries = parseDir(widget.path, res['value']);
      widget.model.fileCache.putDir(
        _computerKey,
        widget.worktree,
        widget.path,
        entries,
      );
      if (!listEquals(_entries, entries) || _error != null) {
        setState(() {
          _entries = entries;
          _error = null;
        });
      }
    } on RpcException catch (error) {
      if (!mounted) return;
      if (error.code == 'not_found') {
        widget.model.fileCache.removeDir(
          _computerKey,
          widget.worktree,
          widget.path,
        );
        setState(() => _error = friendlyError(error, context.l10n));
        return;
      }
      if (!quiet || _entries == null) {
        setState(() => _error = friendlyError(error, context.l10n));
      }
    } catch (error) {
      if (mounted && (!quiet || _entries == null)) {
        setState(() => _error = friendlyError(error, context.l10n));
      }
    }
  }

  void _openEntry(FileEntry entry) {
    final nav = Navigator.of(context);
    if (entry.dir) {
      nav.push(
        MaterialPageRoute<void>(
          builder: (_) => DirectoryViewer(
            model: widget.model,
            worktree: widget.worktree,
            path: entry.path,
          ),
        ),
      );
      return;
    }
    final siblings = isMediaPath(entry.path)
        ? [
            for (final item in _entries ?? const <FileEntry>[])
              if (!item.dir && isMediaPath(item.path)) item.path,
          ]
        : const <String>[];
    nav.push(
      MaterialPageRoute<void>(
        builder: (_) => FileViewer(
          model: widget.model,
          worktree: widget.worktree,
          path: entry.path,
          siblings: siblings,
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    if (_error != null) {
      return EmptyState(
        icon: Reicons.error,
        text: _error!,
        error: true,
        action: TextButton(
          onPressed: _load,
          child: Text(context.l10n.commonRetry),
        ),
      );
    }
    final entries = _entries;
    if (entries == null) return const Center(child: PosseLoader());
    if (entries.isEmpty) {
      return EmptyState(
        icon: Reicons.folderOpen,
        text: context.l10n.filesEmptyFolder,
      );
    }
    return ListView.builder(
      padding: const EdgeInsets.only(bottom: 32),
      itemCount: entries.length,
      itemBuilder: (context, i) {
        final e = entries[i];
        return InkWell(
          onTap: () => _openEntry(e),
          onLongPress: e.dir
              ? null
              : () => showSaveSheet(
                  context,
                  to: saveTarget(e.path),
                  onSave: (to) => _download(
                    context,
                    widget.model,
                    widget.worktree,
                    e.path,
                    to: to,
                  ),
                ),
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 12),
            child: SizedBox(
              height: 40,
              child: Row(
                children: [
                  FileIconView(
                    e.name,
                    size: Ic.medium,
                    dir: e.dir,
                    link: e.link,
                  ),
                  const SizedBox(width: 10),
                  Expanded(
                    child: Text(
                      e.name,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(fontSize: Fs.body, color: c.text),
                    ),
                  ),
                  if (e.dir) ...[
                    const SizedBox(width: 8),
                    ReiconView(
                      Reicons.chevronRight,
                      size: Ic.medium,
                      color: c.faint,
                    ),
                  ],
                ],
              ),
            ),
          ),
        );
      },
    );
  }
}

/// 一张图片：经 `files.readPreview` 取来，双指放大。
class _ImageFile extends StatefulWidget {
  const _ImageFile({
    super.key,
    required this.rpc,
    required this.worktree,
    required this.path,
    required this.onReady,
    this.onDirectory,
  });

  final PhoneRpc rpc;
  final String worktree;
  final String path;
  final ValueChanged<Uint8List> onReady;
  final VoidCallback? onDirectory;

  @override
  State<_ImageFile> createState() => _ImageFileState();
}

class _ImageFileState extends State<_ImageFile> {
  Uint8List? _image;
  var _binary = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    _load();
  }

  Future<void> _load() async {
    try {
      final res = await widget.rpc.call(
        'files.readPreview',
        fileRpcParams(widget.worktree, widget.path),
      );
      final content = res['content'];
      if (!mounted) return;
      if (res['isImage'] == true &&
          (content is String || content is Uint8List)) {
        final bytes = rpcBytes(content);
        setState(() => _image = bytes);
        widget.onReady(bytes);
      } else {
        setState(() => _binary = true);
      }
    } on RpcException catch (error) {
      if (!mounted) return;
      if (error.code == 'not_a_file' && widget.onDirectory != null) {
        widget.onDirectory!();
        return;
      }
      setState(() => _error = friendlyError(error, context.l10n));
    } catch (error) {
      if (mounted) setState(() => _error = friendlyError(error, context.l10n));
    }
  }

  @override
  Widget build(BuildContext context) {
    if (_error != null) {
      return EmptyState(
        icon: Reicons.error,
        text: _error!,
        error: true,
      );
    }
    if (_binary) {
      return EmptyState(
        icon: Reicons.file,
        text: context.l10n.filesBinary,
      );
    }
    final image = _image;
    if (image == null) return const Center(child: PosseLoader());
    return ZoomImage(child: Image.memory(image));
  }
}

/// SVG 文件预览：与图片一致支持双指缩放和平移，并垫柔和棋盘格区分透明区域。
class _SvgPreview extends StatefulWidget {
  const _SvgPreview({super.key, required this.source});

  final String source;

  @override
  State<_SvgPreview> createState() => _SvgPreviewState();
}

class _SvgPreviewState extends State<_SvgPreview> {
  late Uint8List? _bytes = _prepare(widget.source);

  @override
  void didUpdateWidget(_SvgPreview old) {
    super.didUpdateWidget(old);
    if (old.source != widget.source) {
      _bytes = _prepare(widget.source);
    }
  }

  static Uint8List? _prepare(String source) {
    final trimmed = source.trimLeft();
    if (!trimmed.contains('<svg')) return null;
    return fixSvgText(Uint8List.fromList(utf8.encode(source)));
  }

  @override
  Widget build(BuildContext context) {
    final bytes = _bytes;
    if (bytes == null) {
      return EmptyState(
        icon: Reicons.error,
        text: context.l10n.filesSvgError,
        error: true,
      );
    }
    final c = PosseColors.of(context);
    return ZoomImage(
      child: Center(
        child: Padding(
          padding: const EdgeInsets.all(16),
          child: CustomPaint(
            painter: _CheckerPainter(
              lightColor: c.checkerLight,
              darkColor: c.checkerDark,
            ),
            child: SvgPicture.memory(
              bytes,
              fit: BoxFit.contain,
              errorBuilder: (context, _, _) => ColoredBox(
                color: c.canvas,
                child: EmptyState(
                  icon: Reicons.error,
                  text: context.l10n.filesSvgError,
                  error: true,
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }
}

class _CheckerPainter extends CustomPainter {
  const _CheckerPainter({required this.lightColor, required this.darkColor});

  final Color lightColor;
  final Color darkColor;

  @override
  void paint(Canvas canvas, Size size) {
    const tile = 8.0;
    final lightPaint = Paint()..color = lightColor;
    final darkPaint = Paint()..color = darkColor;
    canvas.drawRect(Offset.zero & size, lightPaint);
    for (double y = 0; y < size.height; y += tile) {
      final row = (y / tile).floor();
      for (double x = 0; x < size.width; x += tile) {
        final col = (x / tile).floor();
        if ((row + col).isOdd) {
          canvas.drawRect(
            Rect.fromLTWH(
              x,
              y,
              math.min(tile, size.width - x),
              math.min(tile, size.height - y),
            ),
            darkPaint,
          );
        }
      }
    }
  }

  @override
  bool shouldRepaint(_CheckerPainter oldDelegate) =>
      oldDelegate.lightColor != lightColor ||
      oldDelegate.darkColor != darkColor;
}

/// 源码：左边行号，不折行，整块横向滚动，缩进对得齐。认得出语言时着色，太大的文件不着色。
class _CodeView extends StatefulWidget {
  const _CodeView({required this.text, this.language, this.notice});

  final String text;
  final String? language;
  final Widget? notice;

  @override
  State<_CodeView> createState() => _CodeViewState();
}

class _CodeViewState extends State<_CodeView> {
  late List<String> _lines;
  late String _code;
  late int _widest;

  @override
  void initState() {
    super.initState();
    _split();
  }

  @override
  void didUpdateWidget(_CodeView old) {
    super.didUpdateWidget(old);
    if (old.text != widget.text) _split();
  }

  void _split() {
    final lines = const LineSplitter().convert(widget.text);
    _lines = lines.isEmpty ? [''] : lines;
    _code = _lines.join('\n');
    _widest = _lines.fold(0, (n, line) => math.max(n, codeColumns(line)));
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final style = codeStyle(c);
    final faint = style.copyWith(color: c.faint);
    final gutter = '${_lines.length}'.length;
    final language = widget.language;
    final big = language != null && _code.length > highlightLimit;

    Widget row(int i, HlLines? hl) {
      final last = i == _lines.length - 1;
      final segs = hl != null && i < hl.length ? hl[i] : null;
      return Padding(
        padding: EdgeInsets.only(
          left: codePadding.left,
          right: codePadding.right,
        ),
        child: Row(
          children: [
            SelectionContainer.disabled(
              child: Text('${i + 1}'.padLeft(gutter), style: faint),
            ),
            const SizedBox(width: codeGutterGap),
            Expanded(
              child: Text.rich(
                TextSpan(
                  children: [
                    if (segs != null)
                      ...lineSpans(segs, c)
                    else
                      TextSpan(text: _lines[i]),
                    if (!last) const TextSpan(text: '\n'),
                  ],
                ),
                maxLines: 1,
                softWrap: false,
                style: style,
              ),
            ),
          ],
        ),
      );
    }

    return SelectionArea(
      child: Highlighted(
        code: _code,
        language: language,
        builder: (context, hl) => CodeLines(
          columns: gutter + _widest,
          extra: codePadding.horizontal + codeGutterGap,
          header: [
            ?widget.notice,
            if (big) CodeNotice(context.l10n.filesNoHighlight),
          ],
          itemCount: _lines.length,
          prototype: row(0, null),
          itemBuilder: (context, i) => row(i, hl),
        ),
      ),
    );
  }
}

/// 工作区路径（用户目录写成 ~），文件页的副标题用。
String worktreePath(PosseAppModel model, String worktree) {
  for (final row in model.worktrees) {
    if (row.id == worktree) return tildePath(row.path);
  }
  return '';
}

/// 会话页、终端页顶栏上的按钮：打开和项目详情一样的"改动 | 文件 | 历史"页，不离开会话也能看 git、文件和这个目录的会话历史。
class FilesButton extends StatelessWidget {
  const FilesButton({
    super.key,
    required this.model,
    required this.worktree,
    required this.title,
  });

  final PosseAppModel model;
  final String worktree;
  final String title;

  @override
  Widget build(BuildContext context) {
    return IconButton(
      tooltip: context.l10n.filesChangesAndFiles,
      icon: const ReiconView(Reicons.folder),
      onPressed: () {
        WorktreeRow? row;
        for (final r in model.worktrees) {
          if (r.id == worktree) row = r;
        }
        final nav = Navigator.of(context);
        if (row == null) {
          // 首页的列表还没回来时退回只看文件
          nav.push(
            MaterialPageRoute<void>(
              builder: (_) =>
                  FilesScreen(model: model, worktree: worktree, title: title),
            ),
          );
          return;
        }
        nav.push(
          MaterialPageRoute<void>(
            builder: (_) => TabScreen(model: model, worktree: row!),
          ),
        );
      },
    );
  }
}
