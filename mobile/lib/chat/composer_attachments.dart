import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:image_picker/image_picker.dart' show XFile;

import '../l10n/l10n.dart';
import '../ui/file_icons.dart';
import '../ui/reicon.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'image_pick.dart';
import 'image_upload.dart';

/// 单张托盘图片预览字节上限（16 MB）：超大原图不整份读入内存，退回文件卡片展示。
const maxPreviewImageBytes = 16 << 20;

/// 单个托盘常驻预览字节总预算（32 MB）：多选多张原图时避免堆内存膨胀，超出预算的图片仍保留附件并退回文件卡片。
const maxTrayPreviewBytes = 32 << 20;

/// 输入框托盘里的一项待发附件：图片可预览缩略图，文件展示类型图标与文件名；
/// 发送或「仅填入」时再按目标协议拼装 [remotePath]。
class ComposerAttachment {
  ComposerAttachment({
    required this.name,
    this.bytes,
    this.remotePath,
    this.localPath,
    this.sizeBytes,
    this.isImage = false,
    this.refNumber,
    this.queueHandle,
    this.queueImageRef,
    this.recalledToken,
    this.recalledAttachmentId,
    this.thumbKey,
    this.loadThumb,
  });

  /// 去掉系统临时前缀后的短文件名；剪贴板图片可为空，展示时回退本地化「图片」。
  final String name;

  /// 图片预览/待上传原图字节；非图片文件或超出预算的原图为 null。
  final Uint8List? bytes;

  /// 已传到电脑的远端路径；对话页相册照片在发送前为 null，发送时才上传。
  String? remotePath;

  /// 手机本地缓存文件路径（供跨页切换/冷启动后在忙碌态重走 session.chat.upload.* 分块暂存上传）。
  final String? localPath;

  /// 文件大小（字节），用于托盘与详情面板展示。
  final int? sizeBytes;

  /// 是否按图片类型处理。
  final bool isImage;

  /// 单次草稿周期内的稳定引用编号（删掉前序附件时不重排，避免正文里的 `#2` 错位）。
  final int? refNumber;

  /// 活跃会话从预发送队列召回的 HMAC 附件句柄（含图片与非图片），免重传直接透传 `session.chat.queue.enqueue`。
  final String? queueHandle;

  /// 活跃会话召回图片缩略图预览句柄（经 `session.chat.image` 拉取）。
  final String? queueImageRef;

  /// 讨论预发送队列召回的 24h 租约令牌与附件 ID，免重传直接透传 `recalledAttachments`。
  final String? recalledToken;
  final String? recalledAttachmentId;

  /// 缩略图稳定缓存键，避免父组件每次 build 新建闭包时触发 FutureBuilder 反复退订重订。
  final String? thumbKey;

  /// 召回图片在内存中尚无原图字节时的按需缩略图拉取器。
  final Future<Uint8List?> Function()? loadThumb;

  String get resolvedThumbKey {
    if (thumbKey != null && thumbKey!.isNotEmpty) return thumbKey!;
    if (queueImageRef != null && queueImageRef!.isNotEmpty) {
      return 'qimg:$queueImageRef';
    }
    if (queueHandle != null && queueHandle!.isNotEmpty) {
      return 'qatt:$queueHandle';
    }
    if (recalledToken != null &&
        recalledToken!.isNotEmpty &&
        recalledAttachmentId != null &&
        recalledAttachmentId!.isNotEmpty) {
      return 'rec:$recalledToken/$recalledAttachmentId';
    }
    return name;
  }

  bool get isRecalledQueue =>
      (queueHandle != null && queueHandle!.isNotEmpty) ||
      (queueImageRef != null && queueImageRef!.isNotEmpty);

  bool get isRecalledDiscussion =>
      recalledToken != null &&
      recalledToken!.isNotEmpty &&
      recalledAttachmentId != null &&
      recalledAttachmentId!.isNotEmpty;

  bool get hasImagePreview =>
      isImage && ((bytes != null && bytes!.isNotEmpty) || loadThumb != null);

  int resolvedRef(int index) => refNumber ?? (index + 1);

  /// 用于界面的展示名称：优先原始短名，其次远端路径 basename，最后回退本地化「图片」。
  String displayName(AppLocalizations l) {
    final trimmed = name.trim();
    if (trimmed.isNotEmpty) return trimmed;
    final path = remotePath?.trim() ?? '';
    if (path.isNotEmpty) {
      final slash = path.lastIndexOf('/');
      final base = slash >= 0 ? path.substring(slash + 1) : path;
      if (base.isNotEmpty) return base;
    }
    return l.chatImage;
  }

  /// 紧凑文件大小文本（如 `420 B`、`12 KB`、`2.4 MB`）。
  String? get formattedSize {
    final n = sizeBytes;
    if (n == null || n < 0) return null;
    if (n < 1024) return '$n B';
    if (n < 1024 * 1024) return '${(n / 1024).round()} KB';
    return '${(n / (1024 * 1024)).toStringAsFixed(1)} MB';
  }
}

/// 计算托盘当前常驻图片预览字节总量。
int trayPreviewBytes(Iterable<ComposerAttachment> items) {
  var total = 0;
  for (final item in items) {
    final b = item.bytes;
    if (b != null) total += b.length;
  }
  return total;
}

/// 仅对普通大小且在总预算内的图片读取缩略图字节，避免把超大或多张原图整份常驻内存。
Future<Uint8List?> readImagePreviewBytes(
  XFile file, {
  int maxBytes = maxPreviewImageBytes,
  int? remainingBudget,
}) async {
  if (!isImageFile(file.name)) return null;
  final cap = remainingBudget == null
      ? maxBytes
      : (remainingBudget < maxBytes ? remainingBudget : maxBytes);
  if (cap <= 0) return null;
  try {
    final len = await file.length();
    if (len <= 0 || len > cap) return null;
    return await file.readAsBytes();
  } catch (_) {
    return null;
  }
}

/// 拼装终端草稿正文与已上传附件的远端路径：
/// - [singleLine] 为 true（仅填入）时始终以空格拼成单行；
/// - 发送时：正文为空或单行用空格拼接（兼顾 `cat <path>` 与 Agent 提示），多行正文则按换行追加。
String composeTerminalDraftText(
  String text,
  List<ComposerAttachment> attachments, {
  required bool singleLine,
}) {
  final paths = [
    for (final a in attachments)
      if (a.remotePath case final p? when p.isNotEmpty) shellPath(p),
  ];
  if (paths.isEmpty) return text;
  if (singleLine) {
    final head = text.trim();
    return [if (head.isNotEmpty) head, ...paths].join(' ');
  }
  final trimmed = text.trim();
  if (trimmed.isEmpty) return paths.join(' ');
  if (text.contains('\n') || text.contains('\r')) {
    final body = text.replaceFirst(RegExp(r'\r?\n$'), '');
    return '$body\n${paths.join('\n')}';
  }
  return '${text.trimRight()} ${paths.join(' ')}';
}

/// 附件详情面板里的操作。
enum ComposerAttachmentAction { insertRef, insertPath, copyPath, remove }

/// 点击托盘里的附件弹出详情与操作面板：预览大图、查看远端短路径、插入引用/路径、复制路径或移出。
Future<ComposerAttachmentAction?> showComposerAttachmentSheet(
  BuildContext context, {
  required ComposerAttachment attachment,
  required int index,
  bool showRef = true,
  bool showPath = true,
}) {
  FocusManager.instance.primaryFocus?.unfocus();
  final thumbFuture =
      (attachment.bytes == null || attachment.bytes!.isEmpty)
      ? attachment.loadThumb?.call()
      : null;
  return showModalBottomSheet<ComposerAttachmentAction>(
    context: context,
    showDragHandle: true,
    isScrollControlled: true,
    useSafeArea: true,
    builder: (sheet) {
      final c = PosseColors.of(sheet);
      final l = sheet.l10n;
      final title = attachment.displayName(l);
      final ref = attachment.resolvedRef(index);
      final size = attachment.formattedSize;
      final path = attachment.remotePath?.trim() ?? '';
      final keyboard = MediaQuery.viewInsetsOf(sheet).bottom;
      final bottom = keyboard > 0 ? 0.0 : MediaQuery.paddingOf(sheet).bottom;
      return Padding(
        padding: EdgeInsets.only(bottom: keyboard),
        child: SingleChildScrollView(
          padding: EdgeInsets.fromLTRB(16, 4, 16, bottom + 12),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              if (attachment.hasImagePreview) ...[
                ClipRRect(
                  borderRadius: BorderRadius.circular(Rd.code),
                  child: Container(
                    constraints: const BoxConstraints(maxHeight: 220),
                    color: c.code,
                    alignment: Alignment.center,
                    child: attachment.bytes != null &&
                            attachment.bytes!.isNotEmpty
                        ? Image(
                            image: ResizeImage(
                              MemoryImage(attachment.bytes!),
                              width: 1080,
                              height: 660,
                              policy: ResizeImagePolicy.fit,
                            ),
                            fit: BoxFit.contain,
                            errorBuilder: (_, _, _) => Padding(
                              padding: const EdgeInsets.all(24),
                              child: FileIconView(title, size: Ic.hero),
                            ),
                          )
                        : FutureBuilder<Uint8List?>(
                            future: thumbFuture,
                            builder: (_, snap) {
                              final data = snap.data;
                              if (data != null && data.isNotEmpty) {
                                return Image.memory(
                                  data,
                                  fit: BoxFit.contain,
                                  gaplessPlayback: true,
                                );
                              }
                              return Padding(
                                padding: const EdgeInsets.all(24),
                                child: FileIconView(title, size: Ic.hero),
                              );
                            },
                          ),
                  ),
                ),
                const SizedBox(height: 12),
              ],
              Row(
                children: [
                  if (!attachment.hasImagePreview) ...[
                    FileIconView(title, size: Ic.large),
                    const SizedBox(width: 10),
                  ],
                  Expanded(
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Text(
                          showRef ? '#$ref $title' : title,
                          maxLines: 2,
                          overflow: TextOverflow.ellipsis,
                          style: TextStyle(
                            fontSize: Fs.title,
                            fontWeight: Fw.bold,
                            height: Lh.title,
                            color: c.text,
                          ),
                        ),
                        if (size != null) ...[
                          const SizedBox(height: 2),
                          Text(
                            size,
                            style: TextStyle(
                              fontSize: Fs.small,
                              color: c.muted,
                            ),
                          ),
                        ],
                      ],
                    ),
                  ),
                ],
              ),
              if (showPath) ...[
                const SizedBox(height: 10),
                Container(
                  width: double.infinity,
                  padding: const EdgeInsets.symmetric(
                    horizontal: 10,
                    vertical: 8,
                  ),
                  decoration: BoxDecoration(
                    color: c.code,
                    borderRadius: BorderRadius.circular(Rd.button),
                  ),
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        l.composerAttachmentPathLabel,
                        style: TextStyle(fontSize: Fs.tiny, color: c.faint),
                      ),
                      const SizedBox(height: 2),
                      Text(
                        path.isNotEmpty
                            ? path
                            : l.composerAttachmentPendingPath,
                        style: path.isNotEmpty
                            ? mono(Fs.small, color: c.muted, height: Lh.code)
                            : TextStyle(fontSize: Fs.small, color: c.muted),
                      ),
                    ],
                  ),
                ),
              ],
              const SizedBox(height: 12),
              Section(
                inset: 48,
                margin: EdgeInsets.zero,
                children: [
                  if (showRef)
                    RowTile(
                      key: const Key('attachment-sheet-insert-ref'),
                      leading: ReiconView(
                        Reicons.quote,
                        size: Ic.button,
                        color: c.accent,
                      ),
                      title: Text(l.composerInsertRef(ref)),
                      chevron: false,
                      onTap: () => Navigator.of(
                        sheet,
                      ).pop(ComposerAttachmentAction.insertRef),
                    ),
                  if (showPath && path.isNotEmpty) ...[
                    RowTile(
                      key: const Key('attachment-sheet-insert-path'),
                      leading: ReiconView(
                        Reicons.input,
                        size: Ic.button,
                        color: c.accent,
                      ),
                      title: Text(l.composerInsertPath),
                      chevron: false,
                      onTap: () => Navigator.of(
                        sheet,
                      ).pop(ComposerAttachmentAction.insertPath),
                    ),
                    RowTile(
                      key: const Key('attachment-sheet-copy-path'),
                      leading: ReiconView(
                        Reicons.copy,
                        size: Ic.button,
                        color: c.muted,
                      ),
                      title: Text(l.composerCopyPath),
                      chevron: false,
                      onTap: () => Navigator.of(
                        sheet,
                      ).pop(ComposerAttachmentAction.copyPath),
                    ),
                  ],
                  RowTile(
                    key: const Key('attachment-sheet-remove'),
                    leading: ReiconView(
                      Reicons.trash,
                      size: Ic.button,
                      color: c.danger,
                    ),
                    title: Text(
                      l.composerRemoveAttachment,
                      style: TextStyle(color: c.danger),
                    ),
                    chevron: false,
                    onTap: () => Navigator.of(
                      sheet,
                    ).pop(ComposerAttachmentAction.remove),
                  ),
                ],
              ),
            ],
          ),
        ),
      );
    },
  );
}

/// 输入胶囊顶部的统一横向附件托盘：图片展示 48×48 缩略图，文件展示类型图标卡片，均带删除角标（可选 `#编号`）。
class ComposerAttachmentTray extends StatelessWidget {
  const ComposerAttachmentTray({
    super.key,
    required this.attachments,
    required this.enabled,
    required this.onRemove,
    this.onTap,
    this.showRef = true,
  });

  final List<ComposerAttachment> attachments;
  final bool enabled;
  final ValueChanged<int> onRemove;
  final ValueChanged<int>? onTap;
  final bool showRef;

  @override
  Widget build(BuildContext context) {
    if (attachments.isEmpty) return const SizedBox.shrink();
    final c = PosseColors.of(context);
    final l = context.l10n;
    return SizedBox(
      key: const Key('composer-attachment-tray'),
      height: 56,
      child: ListView.separated(
        scrollDirection: Axis.horizontal,
        padding: const EdgeInsets.fromLTRB(6, 4, 6, 4),
        itemCount: attachments.length,
        separatorBuilder: (_, _) => const SizedBox(width: 8),
        itemBuilder: (context, index) {
          final item = attachments[index];
          if (item.hasImagePreview) {
            return _ImageTile(
              index: index,
              item: item,
              title: item.displayName(l),
              enabled: enabled,
              showRef: showRef,
              removeTooltip: l.chatRemoveImage,
              colors: c,
              onTap: onTap == null ? null : () => onTap!(index),
              onRemove: () => onRemove(index),
            );
          }
          return _FileTile(
            index: index,
            item: item,
            title: item.displayName(l),
            enabled: enabled,
            showRef: showRef,
            removeTooltip: l.composerRemoveAttachment,
            colors: c,
            onTap: onTap == null ? null : () => onTap!(index),
            onRemove: () => onRemove(index),
          );
        },
      ),
    );
  }
}

class _ImageTile extends StatefulWidget {
  const _ImageTile({
    required this.index,
    required this.item,
    required this.title,
    required this.enabled,
    required this.showRef,
    required this.removeTooltip,
    required this.colors,
    required this.onRemove,
    this.onTap,
  });

  final int index;
  final ComposerAttachment item;
  final String title;
  final bool enabled;
  final bool showRef;
  final String removeTooltip;
  final PosseColors colors;
  final VoidCallback onRemove;
  final VoidCallback? onTap;

  @override
  State<_ImageTile> createState() => _ImageTileState();
}

class _ImageTileState extends State<_ImageTile> {
  Future<Uint8List?>? _thumbFuture;

  @override
  void initState() {
    super.initState();
    _syncThumbFuture();
  }

  @override
  void didUpdateWidget(_ImageTile old) {
    super.didUpdateWidget(old);
    if (old.item.resolvedThumbKey != widget.item.resolvedThumbKey ||
        (old.item.loadThumb == null) != (widget.item.loadThumb == null) ||
        (old.item.bytes == null) != (widget.item.bytes == null)) {
      _syncThumbFuture();
    }
  }

  void _syncThumbFuture() {
    if (widget.item.bytes != null && widget.item.bytes!.isNotEmpty) {
      _thumbFuture = null;
      return;
    }
    _thumbFuture = widget.item.loadThumb?.call();
  }

  @override
  Widget build(BuildContext context) {
    final item = widget.item;
    final ref = item.resolvedRef(widget.index);
    final cachePx = (48 * MediaQuery.devicePixelRatioOf(context))
        .round()
        .clamp(48, 256);
    return GestureDetector(
      key: Key('composer-attachment-${widget.index}'),
      onTap: widget.enabled ? widget.onTap : null,
      child: SizedBox(
        width: 48,
        height: 48,
        child: Stack(
          children: [
            ClipRRect(
              borderRadius: BorderRadius.circular(Rd.button),
              child: item.bytes != null && item.bytes!.isNotEmpty
                  ? Image(
                      image: ResizeImage(
                        MemoryImage(item.bytes!),
                        width: cachePx,
                        height: cachePx,
                        policy: ResizeImagePolicy.fit,
                      ),
                      width: 48,
                      height: 48,
                      fit: BoxFit.cover,
                      errorBuilder: (_, _, _) => Container(
                        width: 48,
                        height: 48,
                        color: widget.colors.fill,
                        alignment: Alignment.center,
                        child: FileIconView(widget.title, size: Ic.medium),
                      ),
                    )
                  : FutureBuilder<Uint8List?>(
                      future: _thumbFuture,
                      builder: (_, snap) {
                        final data = snap.data;
                        if (data != null && data.isNotEmpty) {
                          return Image.memory(
                            data,
                            width: 48,
                            height: 48,
                            cacheWidth: cachePx,
                            fit: BoxFit.cover,
                            gaplessPlayback: true,
                          );
                        }
                        return Container(
                          width: 48,
                          height: 48,
                          color: widget.colors.fill,
                          alignment: Alignment.center,
                          child: FileIconView(widget.title, size: Ic.medium),
                        );
                      },
                    ),
            ),
            if (widget.showRef)
              Positioned(
                left: 2,
                bottom: 2,
                child: DecoratedBox(
                  decoration: BoxDecoration(
                    color: PosseColors.scrimHeavy,
                    borderRadius: BorderRadius.circular(Rd.small),
                  ),
                  child: Padding(
                    padding: const EdgeInsets.symmetric(
                      horizontal: 4,
                      vertical: 2,
                    ),
                    child: Text(
                      '#$ref',
                      style: mono(Fs.tiny, color: Colors.white),
                    ),
                  ),
                ),
              ),
            Positioned(
              top: 0,
              right: 0,
              child: Tooltip(
                message: widget.removeTooltip,
                child: GestureDetector(
                  key: Key('composer-attachment-remove-${widget.index}'),
                  onTap: widget.enabled ? widget.onRemove : null,
                  child: const DecoratedBox(
                    decoration: BoxDecoration(
                      color: PosseColors.scrimHeavy,
                      borderRadius: BorderRadius.only(
                        topRight: Radius.circular(Rd.button),
                        bottomLeft: Radius.circular(Rd.button),
                      ),
                    ),
                    child: SizedBox(
                      width: 18,
                      height: 18,
                      child: ReiconView(
                        Reicons.close,
                        size: Ic.inline,
                        color: Colors.white,
                      ),
                    ),
                  ),
                ),
              ),
            ),
          ],
        ),
      ),
    );
  }
}

class _FileTile extends StatelessWidget {
  const _FileTile({
    required this.index,
    required this.item,
    required this.title,
    required this.enabled,
    required this.showRef,
    required this.removeTooltip,
    required this.colors,
    required this.onRemove,
    this.onTap,
  });

  final int index;
  final ComposerAttachment item;
  final String title;
  final bool enabled;
  final bool showRef;
  final String removeTooltip;
  final PosseColors colors;
  final VoidCallback onRemove;
  final VoidCallback? onTap;

  @override
  Widget build(BuildContext context) {
    final ref = item.resolvedRef(index);
    final size = item.formattedSize;
    final hasMeta = showRef || size != null;
    return GestureDetector(
      key: Key('composer-attachment-$index'),
      onTap: enabled ? onTap : null,
      child: ConstrainedBox(
        constraints: const BoxConstraints(minWidth: 120, maxWidth: 196),
        child: Container(
          height: 48,
          padding: const EdgeInsets.fromLTRB(8, 4, 4, 4),
          decoration: BoxDecoration(
            color: colors.fill,
            borderRadius: BorderRadius.circular(Rd.button),
          ),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              FileIconView(title, size: Ic.medium),
              const SizedBox(width: 6),
              Flexible(
                child: MediaQuery.withClampedTextScaling(
                  maxScaleFactor: 1.0,
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        title,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: TextStyle(
                          fontSize: Fs.small,
                          fontWeight: Fw.medium,
                          color: colors.text,
                        ),
                      ),
                      if (hasMeta) ...[
                        const SizedBox(height: 2),
                        Row(
                          mainAxisSize: MainAxisSize.min,
                          children: [
                            if (showRef)
                              Text(
                                '#$ref',
                                style: TextStyle(
                                  fontSize: Fs.tiny,
                                  color: colors.muted,
                                ),
                              ),
                            if (showRef && size != null)
                              const SizedBox(width: 6),
                            if (size != null)
                              Flexible(
                                child: Text(
                                  size,
                                  maxLines: 1,
                                  overflow: TextOverflow.ellipsis,
                                  style: TextStyle(
                                    fontSize: Fs.tiny,
                                    color: colors.muted,
                                  ),
                                ),
                              ),
                          ],
                        ),
                      ],
                    ],
                  ),
                ),
              ),
              const SizedBox(width: 4),
              Tooltip(
                message: removeTooltip,
                child: GestureDetector(
                  key: Key('composer-attachment-remove-$index'),
                  behavior: HitTestBehavior.opaque,
                  onTap: enabled ? onRemove : null,
                  child: Padding(
                    padding: const EdgeInsets.all(4),
                    child: ReiconView(
                      Reicons.close,
                      size: Ic.inline,
                      color: colors.muted,
                    ),
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}
