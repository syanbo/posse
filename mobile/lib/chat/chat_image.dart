import 'dart:async';
import 'dart:math';
import 'dart:typed_data';

import 'package:flutter/material.dart';

import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../ui/loading.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';

/// 经 `session.chat.image` 拉取到的缩放图片数据。
class ChatImageData {
  const ChatImageData({
    required this.bytes,
    required this.mime,
    required this.width,
    required this.height,
  });

  final Uint8List bytes;
  final String mime;
  final int width;
  final int height;
}

/// 会话消息与排队消息共用的 `session.chat.image` 内存缓存：
/// 合并小缩略图档位（256 / 720 / 2048），按条目上限与 28 MiB 字节预算联合 LRU 淘汰。
class ChatImageCache {
  ChatImageCache(this._rpc, {this.maxBytes = 28 * 1024 * 1024});

  final PhoneRpc? Function() _rpc;
  static const _maxEntries = 40;
  final int maxBytes;
  final _cache = <String, Future<ChatImageData?>>{};
  final _sizes = <String, int>{};
  int _totalBytes = 0;

  /// 将请求尺寸归一到 256 / 720 / 2048 三档，避免同一图片在不同位置按多档尺寸重复缓存。
  static int normalizeMaxPx(int maxPx) {
    if (maxPx <= 256) return 256;
    if (maxPx <= 720) return 720;
    return 2048;
  }

  void _evictIfNeeded() {
    while ((_cache.length > _maxEntries || _totalBytes > maxBytes) &&
        _cache.isNotEmpty) {
      final oldest = _cache.keys.first;
      _cache.remove(oldest);
      _totalBytes -= _sizes.remove(oldest) ?? 0;
    }
  }

  Future<ChatImageData?> load({
    required String handle,
    String? terminal,
    String? agent,
    String? sessionId,
    int maxPx = 720,
  }) {
    final cleanHandle = handle.trim();
    if (cleanHandle.isEmpty) return Future.value(null);
    final bucketPx = normalizeMaxPx(maxPx);
    final key = '$cleanHandle:$bucketPx';
    final hit = _cache.remove(key);
    if (hit != null) {
      _cache[key] = hit;
      return hit;
    }
    final next = _fetch(
      handle: cleanHandle,
      terminal: terminal,
      agent: agent,
      sessionId: sessionId,
      maxPx: bucketPx,
    );
    _cache[key] = next;
    _evictIfNeeded();
    next.then((val) {
      if (!identical(_cache[key], next)) return;
      if (val == null) {
        _cache.remove(key);
        _totalBytes -= _sizes.remove(key) ?? 0;
        return;
      }
      final prev = _sizes[key] ?? 0;
      _sizes[key] = val.bytes.length;
      _totalBytes += val.bytes.length - prev;
      _evictIfNeeded();
    });
    return next;
  }

  Future<ChatImageData?> _fetch({
    required String handle,
    String? terminal,
    String? agent,
    String? sessionId,
    required int maxPx,
  }) async {
    final rpc = _rpc();
    if (rpc == null) return null;
    try {
      final params = <String, Object?>{
        'handle': handle,
        if (terminal != null && terminal.isNotEmpty) 'terminal': terminal,
        if (agent != null && agent.isNotEmpty) 'agent': agent,
        if (sessionId != null && sessionId.isNotEmpty) 'sessionId': sessionId,
        'maxPx': maxPx,
      };
      final res = await rpc.call('session.chat.image', params);
      final bytes = rpcBytes(res['content']);
      if (bytes.isEmpty) return null;
      return ChatImageData(
        bytes: bytes,
        mime: res['mime'] as String? ?? 'image/jpeg',
        width: (res['width'] as num?)?.toInt() ?? 0,
        height: (res['height'] as num?)?.toInt() ?? 0,
      );
    } catch (_) {
      return null;
    }
  }
}

/// 消息内 `image-ref` 块的安全缩略图视图：经 `session.chat.image` 拉取缩略图，点击弹出大图缩放预览。
class ChatImageRefView extends StatefulWidget {
  const ChatImageRefView({
    super.key,
    required this.cache,
    required this.handle,
    required this.label,
    this.terminalId,
    this.agent,
    this.sessionId,
  });

  final ChatImageCache cache;
  final String handle;
  final String label;
  final String? terminalId;
  final String? agent;
  final String? sessionId;

  @override
  State<ChatImageRefView> createState() => _ChatImageRefViewState();
}

class _ChatImageRefViewState extends State<ChatImageRefView> {
  late Future<ChatImageData?> _thumb = _loadThumb();

  Future<ChatImageData?> _loadThumb() => widget.cache.load(
    handle: widget.handle,
    terminal: widget.terminalId,
    agent: widget.agent,
    sessionId: widget.sessionId,
    maxPx: 720,
  );

  @override
  void didUpdateWidget(ChatImageRefView old) {
    super.didUpdateWidget(old);
    if (old.handle != widget.handle ||
        old.terminalId != widget.terminalId ||
        old.agent != widget.agent ||
        old.sessionId != widget.sessionId) {
      _thumb = _loadThumb();
    }
  }

  Future<void> _openPreview() async {
    await showChatImageLightbox(
      context,
      images: [
        ChatLightboxImage(
          label: widget.label,
          loadFull: () async {
            final full = await widget.cache.load(
              handle: widget.handle,
              terminal: widget.terminalId,
              agent: widget.agent,
              sessionId: widget.sessionId,
              maxPx: 2048,
            );
            return full?.bytes;
          },
        ),
      ],
    );
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    return FutureBuilder<ChatImageData?>(
      future: _thumb,
      builder: (context, snap) {
        final data = snap.data;
        if (snap.connectionState == ConnectionState.done && data == null) {
          return Text(
            widget.label,
            style: TextStyle(fontSize: Fs.small, color: c.muted),
          );
        }
        var w = 220.0;
        var h = 140.0;
        if (data != null && data.width > 0 && data.height > 0) {
          final scale = min(min(220.0 / data.width, 260.0 / data.height), 1.0);
          w = max(72.0, data.width * scale);
          h = max(72.0, data.height * scale);
        }
        return Padding(
          padding: const EdgeInsets.only(top: 4, bottom: 4),
          child: GestureDetector(
            key: Key('chat-image-ref-${widget.handle}'),
            onTap: () => unawaited(_openPreview()),
            child: ClipRRect(
              borderRadius: BorderRadius.circular(Rd.code),
              child: Container(
                width: w,
                height: h,
                decoration: BoxDecoration(
                  color: c.fill,
                  borderRadius: BorderRadius.circular(Rd.code),
                  border: Border.all(color: c.line),
                ),
                alignment: Alignment.center,
                child: data == null
                    ? const HexSpinner(size: Ic.medium)
                    : Image.memory(
                        data.bytes,
                        width: w,
                        height: h,
                        cacheWidth: (w * MediaQuery.devicePixelRatioOf(context))
                            .round()
                            .clamp(64, 1440),
                        fit: BoxFit.cover,
                        gaplessPlayback: true,
                      ),
              ),
            ),
          ),
        );
      },
    );
  }
}

/// 预览弹层中的单张图片源（可已有内存字节，也可按需异步拉取）。
class ChatLightboxImage {
  const ChatLightboxImage({
    required this.label,
    this.bytes,
    this.loadFull,
  });

  final String label;
  final Uint8List? bytes;
  final Future<Uint8List?> Function()? loadFull;
}

/// 统一的大图缩放预览弹层（经 showPosseDialog，支持多图翻页与可选单图删除）。
Future<void> showChatImageLightbox(
  BuildContext context, {
  required List<ChatLightboxImage> images,
  int initialIndex = 0,
  Future<bool> Function(int index)? onDelete,
}) async {
  if (images.isEmpty) return;
  await showPosseDialog<void>(
    context: context,
    builder: (_) => _ChatImageLightboxDialog(
      images: List<ChatLightboxImage>.of(images),
      initialIndex: initialIndex.clamp(0, images.length - 1),
      onDelete: onDelete,
    ),
  );
}

class _ChatImageLightboxDialog extends StatefulWidget {
  const _ChatImageLightboxDialog({
    required this.images,
    required this.initialIndex,
    this.onDelete,
  });

  final List<ChatLightboxImage> images;
  final int initialIndex;
  final Future<bool> Function(int index)? onDelete;

  @override
  State<_ChatImageLightboxDialog> createState() =>
      _ChatImageLightboxDialogState();
}

class _ChatImageLightboxDialogState extends State<_ChatImageLightboxDialog> {
  late final List<ChatLightboxImage> _items = List<ChatLightboxImage>.of(
    widget.images,
  );
  late int _index = widget.initialIndex;
  final _loaded = <int, Future<Uint8List?>>{};
  var _deleting = false;

  Future<Uint8List?> _bytesFor(int idx) {
    final item = _items[idx];
    if (item.bytes != null && item.bytes!.isNotEmpty) {
      return Future.value(item.bytes);
    }
    return _loaded.putIfAbsent(
      idx,
      () => item.loadFull?.call() ?? Future.value(null),
    );
  }

  Future<void> _deleteCurrent() async {
    final cb = widget.onDelete;
    if (cb == null || _deleting || _items.isEmpty) return;
    setState(() => _deleting = true);
    try {
      final ok = await cb(_index);
      if (!mounted) return;
      if (ok) {
        _items.removeAt(_index);
        _loaded.clear();
        if (_items.isEmpty) {
          Navigator.of(context).pop();
          return;
        }
        if (_index >= _items.length) _index = _items.length - 1;
      }
    } finally {
      if (mounted) setState(() => _deleting = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    if (_items.isEmpty) return const SizedBox.shrink();
    final cur = _items[_index];
    return Dialog(
      insetPadding: const EdgeInsets.all(16),
      backgroundColor: c.raised,
      child: ConstrainedBox(
        constraints: BoxConstraints(
          maxWidth: MediaQuery.sizeOf(context).width - 32,
          maxHeight: MediaQuery.sizeOf(context).height * 0.84,
        ),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Padding(
              padding: const EdgeInsets.fromLTRB(14, 10, 6, 6),
              child: Row(
                children: [
                  Expanded(
                    child: Text(
                      cur.label.isNotEmpty ? cur.label : l.chatImage,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                        fontSize: Fs.body,
                        fontWeight: Fw.medium,
                        color: c.text,
                      ),
                    ),
                  ),
                  if (_items.length > 1)
                    Padding(
                      padding: const EdgeInsets.symmetric(horizontal: 6),
                      child: Text(
                        '${_index + 1} / ${_items.length}',
                        style: mono(Fs.small, color: c.muted),
                      ),
                    ),
                  if (widget.onDelete != null)
                    IconButton(
                      key: const Key('lightbox-delete'),
                      tooltip: l.chatQueueRemove,
                      icon: ReiconView(
                        Reicons.trash,
                        size: Ic.medium,
                        color: c.danger,
                      ),
                      onPressed: _deleting ? null : () => unawaited(_deleteCurrent()),
                    ),
                  IconButton(
                    tooltip: l.discClose,
                    icon: ReiconView(Reicons.close, size: Ic.medium, color: c.muted),
                    onPressed: () => Navigator.of(context).pop(),
                  ),
                ],
              ),
            ),
            Divider(height: 1, color: c.line),
            Flexible(
              child: Container(
                width: double.infinity,
                color: c.code,
                alignment: Alignment.center,
                child: FutureBuilder<Uint8List?>(
                  key: ValueKey('lb-$_index-${cur.label}'),
                  future: _bytesFor(_index),
                  builder: (context, snap) {
                    if (snap.connectionState != ConnectionState.done) {
                      return const Padding(
                        padding: EdgeInsets.all(32),
                        child: HexSpinner(size: Ic.large),
                      );
                    }
                    final bytes = snap.data;
                    if (bytes == null || bytes.isEmpty) {
                      return Padding(
                        padding: const EdgeInsets.all(24),
                        child: Column(
                          mainAxisSize: MainAxisSize.min,
                          children: [
                            ReiconView(
                              Reicons.brokenImage,
                              size: Ic.hero,
                              color: c.faint,
                            ),
                            const SizedBox(height: 8),
                            Text(
                              l.discDownloadError,
                              style: TextStyle(fontSize: Fs.small, color: c.muted),
                            ),
                          ],
                        ),
                      );
                    }
                    return InteractiveViewer(
                      minScale: 0.5,
                      maxScale: 4.0,
                      child: Image.memory(
                        bytes,
                        fit: BoxFit.contain,
                        gaplessPlayback: true,
                      ),
                    );
                  },
                ),
              ),
            ),
            if (_items.length > 1)
              Padding(
                padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
                child: Row(
                  mainAxisAlignment: MainAxisAlignment.spaceBetween,
                  children: [
                    TextButton(
                      onPressed: () => setState(
                        () => _index = (_index - 1 + _items.length) % _items.length,
                      ),
                      child: const ReiconView(Reicons.chevronLeft, size: Ic.small),
                    ),
                    TextButton(
                      onPressed: () => setState(
                        () => _index = (_index + 1) % _items.length,
                      ),
                      child: const ReiconView(Reicons.chevronRight, size: Ic.small),
                    ),
                  ],
                ),
              ),
          ],
        ),
      ),
    );
  }
}
