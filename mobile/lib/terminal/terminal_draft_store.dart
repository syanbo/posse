import 'dart:async';
import 'dart:convert';

import 'package:shared_preferences/shared_preferences.dart';

import '../chat/composer_attachments.dart';

/// 单条会话草稿快照：在终端底栏与对话页输入框之间共享未发送的正文、附件与引用编号。
class SessionDraft {
  SessionDraft({
    required this.text,
    List<ComposerAttachment> attachments = const [],
    int attachmentSeq = 0,
    required this.updatedAt,
  }) : attachments = List<ComposerAttachment>.unmodifiable(attachments),
       attachmentSeq = _resolveSeq(attachmentSeq, attachments);

  final String text;
  final List<ComposerAttachment> attachments;
  final int attachmentSeq;
  final int updatedAt;

  bool get isEmpty => text.isEmpty && attachments.isEmpty;

  /// 已拿到远端路径的附件：终端页发送/仅填入和冷启动持久化均只使用这一部分。
  List<ComposerAttachment> get uploadedAttachments => [
    for (final a in attachments)
      if (a.remotePath != null && a.remotePath!.isNotEmpty) a,
  ];

  /// 尚未上传到电脑的附件（对话页相册/剪贴板待传图，仅在内存生命周期内保留）。
  List<ComposerAttachment> get pendingUploadAttachments => [
    for (final a in attachments)
      if (a.remotePath == null || a.remotePath!.isEmpty) a,
  ];

  /// 终端页可见的非空草稿（正文或已上传附件任一非空）。
  bool get hasTerminalContent =>
      text.isNotEmpty || uploadedAttachments.isNotEmpty;

  SessionDraft copyWith({
    String? text,
    List<ComposerAttachment>? attachments,
    int? attachmentSeq,
    int? updatedAt,
  }) {
    final nextAttachments = attachments ?? this.attachments;
    return SessionDraft(
      text: text ?? this.text,
      attachments: nextAttachments,
      attachmentSeq: attachmentSeq ?? this.attachmentSeq,
      updatedAt: updatedAt ?? this.updatedAt,
    );
  }

  /// 可持久化落盘的附件：含已上传远端路径、本地文件路径或活跃会话召回句柄（绝不把图片原字节写入 SharedPreferences）。
  List<ComposerAttachment> get persistableAttachments => [
    for (final a in attachments)
      if ((a.remotePath != null && a.remotePath!.isNotEmpty) ||
          a.isRecalledQueue ||
          (a.localPath != null && a.localPath!.isNotEmpty))
        a,
  ];

  /// 落盘 JSON：保留正文与可持久化附件元数据（含 remotePath、localPath、queueHandle、queueImageRef）。
  Map<String, Object?>? toPersistJson() {
    final saved = persistableAttachments;
    if (text.isEmpty && saved.isEmpty) return null;
    return {
      if (text.isNotEmpty) 'text': text,
      if (saved.isNotEmpty)
        'attachments': [
          for (final a in saved)
            {
              'name': a.name,
              if (a.remotePath != null && a.remotePath!.isNotEmpty)
                'remotePath': a.remotePath,
              if (a.localPath != null && a.localPath!.isNotEmpty)
                'localPath': a.localPath,
              if (a.queueHandle != null && a.queueHandle!.isNotEmpty)
                'queueHandle': a.queueHandle,
              if (a.queueImageRef != null && a.queueImageRef!.isNotEmpty)
                'queueImageRef': a.queueImageRef,
              if (a.sizeBytes != null) 'sizeBytes': a.sizeBytes,
              if (a.isImage) 'isImage': true,
              if (a.refNumber != null) 'refNumber': a.refNumber,
            },
        ],
      if (attachmentSeq > 0) 'attachmentSeq': attachmentSeq,
      'updatedAt': updatedAt,
    };
  }

  static SessionDraft? fromPersistJson(Object? raw) {
    if (raw is! Map) return null;
    final text = raw['text'] is String ? raw['text'] as String : '';
    final attachments = <ComposerAttachment>[];
    final rawAtts = raw['attachments'];
    if (rawAtts is List) {
      for (final item in rawAtts) {
        if (item is! Map) continue;
        final remotePath = item['remotePath'] is String
            ? (item['remotePath'] as String).trim()
            : '';
        final localPath = item['localPath'] is String
            ? (item['localPath'] as String).trim()
            : '';
        final queueHandle = item['queueHandle'] is String
            ? (item['queueHandle'] as String).trim()
            : '';
        final queueImageRef = item['queueImageRef'] is String
            ? (item['queueImageRef'] as String).trim()
            : '';
        if (remotePath.isEmpty &&
            localPath.isEmpty &&
            queueHandle.isEmpty &&
            queueImageRef.isEmpty) {
          continue;
        }
        final name = item['name'] is String ? item['name'] as String : '';
        final size = item['sizeBytes'] is num
            ? (item['sizeBytes'] as num).toInt()
            : null;
        final ref = item['refNumber'] is num
            ? (item['refNumber'] as num).toInt()
            : null;
        attachments.add(
          ComposerAttachment(
            name: name,
            remotePath: remotePath.isNotEmpty ? remotePath : null,
            localPath: localPath.isNotEmpty ? localPath : null,
            queueHandle: queueHandle.isNotEmpty ? queueHandle : null,
            queueImageRef: queueImageRef.isNotEmpty ? queueImageRef : null,
            sizeBytes: size,
            isImage: item['isImage'] == true,
            refNumber: ref,
          ),
        );
      }
    }
    if (text.isEmpty && attachments.isEmpty) return null;
    final seq = raw['attachmentSeq'] is num
        ? (raw['attachmentSeq'] as num).toInt()
        : 0;
    final updatedAt = raw['updatedAt'] is num
        ? (raw['updatedAt'] as num).toInt()
        : 0;
    return SessionDraft(
      text: text,
      attachments: attachments,
      attachmentSeq: seq,
      updatedAt: updatedAt,
    );
  }

  static int _resolveSeq(int seq, List<ComposerAttachment> attachments) {
    var out = seq > 0 ? seq : 0;
    for (final a in attachments) {
      final ref = a.refNumber ?? 0;
      if (ref > out) out = ref;
    }
    return out;
  }
}

/// 会话草稿持久化接口（测试注入内存实现，线上走 SharedPreferences）。
abstract class DraftPersistence {
  Future<String?> read();
  Future<void> write(String? data);
}

class PrefsDraftPersistence implements DraftPersistence {
  static const _key = 'posse.session.drafts.v1';

  @override
  Future<String?> read() async {
    final prefs = await SharedPreferences.getInstance();
    return prefs.getString(_key);
  }

  @override
  Future<void> write(String? data) async {
    final prefs = await SharedPreferences.getInstance();
    if (data == null || data.isEmpty) {
      await prefs.remove(_key);
    } else {
      await prefs.setString(_key, data);
    }
  }
}

class MemoryDraftPersistence implements DraftPersistence {
  String? value;

  @override
  Future<String?> read() async => value;

  @override
  Future<void> write(String? data) async {
    value = (data == null || data.isEmpty) ? null : data;
  }
}

/// 跨终端页与对话页共享的未发送草稿仓库：
/// - 内存按 `(hostKey, terminalId)` 同步读写，进页首帧即可恢复且无异步竞态；
/// - 300ms 防抖写入持久化，离页与退后台时立即 flush；
/// - 跨会话预览图字节受统一预算约束，超限或系统内存告警时仅剥离已上传附件的缩略图字节。
class SessionDraftStore {
  SessionDraftStore({
    DraftPersistence? persistence,
    this.maxEntries = defaultMaxEntries,
    this.maxTotalPreviewBytes = maxTrayPreviewBytes,
    this.debounce = const Duration(milliseconds: 300),
    int Function()? nowMs,
  }) : _persistence = persistence ?? PrefsDraftPersistence(),
       _nowMs = nowMs ?? (() => DateTime.now().millisecondsSinceEpoch);

  static const defaultMaxEntries = 60;

  final DraftPersistence _persistence;
  final int maxEntries;
  final int maxTotalPreviewBytes;
  final Duration debounce;
  final int Function() _nowMs;

  final Map<String, SessionDraft> _entries = <String, SessionDraft>{};
  final Set<String> _dirtyKeys = <String>{};
  Timer? _saveTimer;
  var _dirty = false;
  var _disposed = false;
  var _loaded = false;
  Future<void> _writeChain = Future<void>.value();

  static String _keyOf(String hostKey, String terminalId) =>
      '$hostKey\x00$terminalId';

  static (String, String)? _splitKey(String key) {
    final idx = key.indexOf('\x00');
    if (idx < 0) return null;
    return (key.substring(0, idx), key.substring(idx + 1));
  }

  bool get isLoaded => _loaded;
  int get length => _entries.length;

  /// 冷启动从持久化恢复草稿；不覆盖加载完成前内存里刚写入或刚删除的键。
  Future<void> load() async {
    String? raw;
    try {
      raw = await _persistence.read();
    } catch (_) {
      raw = null;
    }
    if (_disposed) return;
    _loaded = true;
    if (raw == null || raw.trim().isEmpty) return;
    try {
      final decoded = jsonDecode(raw);
      if (decoded is! Map) return;
      final items = decoded['items'];
      if (items is! Map) return;
      for (final entry in items.entries) {
        final key = entry.key;
        if (key is! String || _dirtyKeys.contains(key)) continue;
        final parts = _splitKey(key);
        if (parts == null || parts.$2.isEmpty) continue;
        final draft = SessionDraft.fromPersistJson(entry.value);
        if (draft == null) continue;
        final existing = _entries[key];
        if (existing == null || draft.updatedAt > existing.updatedAt) {
          _entries[key] = draft;
        }
      }
      _pruneLru();
    } catch (_) {
      // 损坏的旧持久化忽略，不阻塞启动
    }
  }

  /// 同步读取某会话草稿；没有或为空时返回 null。
  SessionDraft? read(String hostKey, String terminalId) {
    if (terminalId.isEmpty) return null;
    final entry = _entries[_keyOf(hostKey, terminalId)];
    if (entry == null || entry.isEmpty) return null;
    return entry;
  }

  /// 保存或清空某会话草稿。
  /// [preservePendingUploads] 为 true 时（终端页写入）：保留同会话在对话页暂存但尚未上传的图片，
  /// 避免在终端页编辑或发完文字后意外丢失对话页待传图。
  void save({
    required String hostKey,
    required String terminalId,
    required String text,
    List<ComposerAttachment> attachments = const [],
    int attachmentSeq = 0,
    bool preservePendingUploads = false,
  }) {
    if (_disposed || terminalId.isEmpty) return;
    final key = _keyOf(hostKey, terminalId);
    final mergedAttachments = <ComposerAttachment>[...attachments];
    var seq = attachmentSeq;
    if (preservePendingUploads) {
      final prev = _entries[key];
      if (prev != null) {
        for (final item in prev.pendingUploadAttachments) {
          if (!mergedAttachments.contains(item)) {
            mergedAttachments.add(item);
          }
        }
        if (prev.attachmentSeq > seq && mergedAttachments.isNotEmpty) {
          seq = prev.attachmentSeq;
        }
      }
    }
    _dirtyKeys.add(key);
    if (text.isEmpty && mergedAttachments.isEmpty) {
      if (_entries.remove(key) != null) {
        _schedulePersist();
      }
      return;
    }
    _entries[key] = SessionDraft(
      text: text,
      attachments: mergedAttachments,
      attachmentSeq: seq,
      updatedAt: _nowMs(),
    );
    _pruneLru();
    _enforcePreviewBudget();
    _schedulePersist();
  }

  /// 对话页发送失败且页面已退出时，把未能发出的正文与附件并回该会话草稿并立即落盘。
  void mergeFailedSubmission({
    required String hostKey,
    required String terminalId,
    required String text,
    List<ComposerAttachment> attachments = const [],
  }) {
    if (_disposed || terminalId.isEmpty) return;
    if (text.isEmpty && attachments.isEmpty) return;
    final prev = read(hostKey, terminalId);
    final mergedText = [
      text,
      prev?.text ?? '',
    ].where((s) => s.isNotEmpty).join('\n');
    final mergedAttachments = <ComposerAttachment>[
      ...attachments,
      ...?prev?.attachments.where((a) => !attachments.contains(a)),
    ];
    save(
      hostKey: hostKey,
      terminalId: terminalId,
      text: mergedText,
      attachments: mergedAttachments,
      attachmentSeq: prev?.attachmentSeq ?? 0,
    );
    unawaited(flush());
  }

  /// 立即删除某会话草稿。
  void remove(String hostKey, String terminalId) {
    if (_disposed || terminalId.isEmpty) return;
    final key = _keyOf(hostKey, terminalId);
    _dirtyKeys.add(key);
    if (_entries.remove(key) != null) {
      _schedulePersist();
    }
  }

  /// 忘掉一台电脑时同步清理该电脑下全部草稿并立即写盘。
  Future<void> clearHost(String hostKey) async {
    if (_disposed) return;
    final prefix = '$hostKey\x00';
    final removed = <String>[];
    _entries.removeWhere((k, _) {
      if (!k.startsWith(prefix)) return false;
      removed.add(k);
      return true;
    });
    for (final k in removed) {
      _dirtyKeys.add(k);
    }
    if (removed.isNotEmpty) {
      _dirty = true;
      await flush();
    }
  }

  /// 收到系统内存警告时剥离所有已上传附件的缩略图字节，保留正文、远端路径和对话页未上传图。
  void evictPreviewBytes() {
    for (final entry in _entries.entries.toList()) {
      final stripped = _stripUploadedPreviewBytes(entry.value);
      if (!identical(stripped, entry.value)) {
        _entries[entry.key] = stripped;
      }
    }
  }

  /// 取消防抖并立即将内存草稿落盘。
  Future<void> flush() {
    _saveTimer?.cancel();
    _saveTimer = null;
    if (!_dirty) return _writeChain;
    _dirty = false;
    final encoded = _encodeAll();
    _writeChain = _writeChain
        .catchError((Object _) {})
        .then((_) => _persistence.write(encoded))
        .catchError((Object _) {});
    return _writeChain;
  }

  void dispose() {
    _disposed = true;
    _saveTimer?.cancel();
    _saveTimer = null;
  }

  void _schedulePersist() {
    _dirty = true;
    _saveTimer?.cancel();
    _saveTimer = Timer(debounce, () {
      unawaited(flush());
    });
  }

  void _pruneLru() {
    if (_entries.length <= maxEntries) return;
    final sorted = _entries.entries.toList()
      ..sort((a, b) => a.value.updatedAt.compareTo(b.value.updatedAt));
    final excess = _entries.length - maxEntries;
    for (var i = 0; i < excess; i++) {
      _entries.remove(sorted[i].key);
    }
  }

  void _enforcePreviewBudget() {
    var total = 0;
    for (final entry in _entries.values) {
      total += trayPreviewBytes(entry.attachments);
    }
    if (total <= maxTotalPreviewBytes) return;
    final sorted = _entries.entries.toList()
      ..sort((a, b) => a.value.updatedAt.compareTo(b.value.updatedAt));
    for (final item in sorted) {
      if (total <= maxTotalPreviewBytes) break;
      final before = trayPreviewBytes(item.value.attachments);
      final stripped = _stripUploadedPreviewBytes(item.value);
      if (!identical(stripped, item.value)) {
        _entries[item.key] = stripped;
        total -= before - trayPreviewBytes(stripped.attachments);
      }
    }
  }

  static SessionDraft _stripUploadedPreviewBytes(SessionDraft draft) {
    var changed = false;
    final next = <ComposerAttachment>[];
    for (final a in draft.attachments) {
      final hasRemote = a.remotePath != null && a.remotePath!.isNotEmpty;
      if (hasRemote && a.bytes != null) {
        changed = true;
        next.add(
          ComposerAttachment(
            name: a.name,
            remotePath: a.remotePath,
            localPath: a.localPath,
            queueHandle: a.queueHandle,
            queueImageRef: a.queueImageRef,
            thumbKey: a.thumbKey,
            loadThumb: a.loadThumb,
            sizeBytes: a.sizeBytes,
            isImage: a.isImage,
            refNumber: a.refNumber,
          ),
        );
      } else {
        next.add(a);
      }
    }
    if (!changed) return draft;
    return draft.copyWith(attachments: next);
  }

  String? _encodeAll() {
    final items = <String, Object?>{};
    for (final entry in _entries.entries) {
      final encoded = entry.value.toPersistJson();
      if (encoded != null) {
        items[entry.key] = encoded;
      }
    }
    if (items.isEmpty) return null;
    return jsonEncode({'v': 1, 'items': items});
  }
}
