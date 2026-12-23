import 'package:flutter/material.dart';
import 'package:file_selector/file_selector.dart';
import 'package:flutter/services.dart';
import 'package:image_picker/image_picker.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import '../ui/reicon.dart';

/// 对话一次最多带这么多张，避免一串大图堵住连接。
const maxChatImages = 9;

const _maxSide = 2048.0;
const _quality = 85;

/// 对话页选图从哪来：相册（照片和视频）、相机、剪贴板、「文件」App。
enum ImageAsk { gallery, camera, clipboard, files }

/// 问从哪选图。取消时返回 null。
Future<ImageAsk?> askImageSource(BuildContext context) {
  FocusManager.instance.primaryFocus?.unfocus();
  return showModalBottomSheet<ImageAsk>(
    context: context,
    showDragHandle: true,
    isScrollControlled: true,
    useSafeArea: true,
    builder: (sheet) {
      final c = PosseColors.of(sheet);
      final keyboard = MediaQuery.viewInsetsOf(sheet).bottom;
      final bottom = keyboard > 0 ? 0.0 : MediaQuery.paddingOf(sheet).bottom;
      return Padding(
        padding: EdgeInsets.only(bottom: keyboard),
        child: SingleChildScrollView(
          padding: EdgeInsets.only(bottom: bottom),
          child: Section(
            inset: 48,
            children: [
              RowTile(
                leading: ReiconView(
                  Reicons.image,
                  size: Ic.button,
                  color: c.accent,
                ),
                title: Text(sheet.l10n.chatPickFromLibraryMulti),
                onTap: () => Navigator.of(sheet).pop(ImageAsk.gallery),
              ),
              RowTile(
                leading: ReiconView(
                  Reicons.camera,
                  size: Ic.button,
                  color: c.accent,
                ),
                title: Text(sheet.l10n.chatTakePhoto),
                onTap: () => Navigator.of(sheet).pop(ImageAsk.camera),
              ),
              RowTile(
                leading: ReiconView(
                  Reicons.paste,
                  size: Ic.button,
                  color: c.accent,
                ),
                title: Text(sheet.l10n.chatPasteFromClipboard),
                onTap: () => Navigator.of(sheet).pop(ImageAsk.clipboard),
              ),
              RowTile(
                leading: ReiconView(
                  Reicons.folder,
                  size: Ic.button,
                  color: c.accent,
                ),
                title: Text(sheet.l10n.chatPickFromFiles),
                onTap: () => Navigator.of(sheet).pop(ImageAsk.files),
              ),
            ],
          ),
        ),
      );
    },
  );
}

/// 相册或相机里的一张。取消时返回 null。最长边压到 2048。
Future<Uint8List?> pickOneImage(ImageSource source) async {
  final file = await _pick(
    source,
    () => ImagePicker().pickImage(
      source: source,
      maxWidth: _maxSide,
      maxHeight: _maxSide,
      imageQuality: _quality,
    ),
  );
  if (file == null) return null;
  return file.readAsBytes();
}

/// 头像从相册选一张：常驻进程会裁成 256 的正方形，最长边压到 1024 就够，请求也小。取消时返回 null。
Future<Uint8List?> pickAvatarImage() async {
  final file = await _pick(
    ImageSource.gallery,
    () => ImagePicker().pickImage(
      source: ImageSource.gallery,
      maxWidth: 1024,
      maxHeight: 1024,
      imageQuality: 90,
    ),
  );
  if (file == null) return null;
  return file.readAsBytes();
}

/// 没给权限时换成 [PhoneError]，按拍照还是选照片说清楚缺的是哪个权限。
Future<T?> _pick<T>(ImageSource source, Future<T?> Function() run) async {
  try {
    return await run();
  } on PlatformException catch (error) {
    final code = error.code;
    if (code.contains('denied') || code.contains('restricted')) {
      throw PhoneError(
        source == ImageSource.camera
            ? PhoneError.noCameraAccess
            : PhoneError.noPhotoAccess,
      );
    }
    rethrow;
  }
}

/// 快捷键栏「发送文件」从哪选：相册里的照片和视频、拍照、「文件」App。
enum FileAsk { gallery, camera, files }

/// 问从哪选文件。取消时返回 null。
Future<FileAsk?> askFileSource(BuildContext context) {
  FocusManager.instance.primaryFocus?.unfocus();
  return showModalBottomSheet<FileAsk>(
    context: context,
    showDragHandle: true,
    isScrollControlled: true,
    useSafeArea: true,
    builder: (sheet) {
      final c = PosseColors.of(sheet);
      final keyboard = MediaQuery.viewInsetsOf(sheet).bottom;
      final bottom = keyboard > 0 ? 0.0 : MediaQuery.paddingOf(sheet).bottom;
      Widget row(FileAsk ask, ReiconData icon, String title) => RowTile(
        key: Key('file-ask-${ask.name}'),
        leading: ReiconView(icon, size: Ic.button, color: c.accent),
        title: Text(title),
        chevron: false,
        onTap: () => Navigator.of(sheet).pop(ask),
      );
      return Padding(
        padding: EdgeInsets.only(bottom: keyboard),
        child: SingleChildScrollView(
          padding: EdgeInsets.only(bottom: bottom),
          child: Section(
            inset: 48,
            children: [
              row(
                FileAsk.gallery,
                Reicons.photoLibrary,
                sheet.l10n.chatPickFromLibraryMulti,
              ),
              row(
                FileAsk.camera,
                Reicons.camera,
                sheet.l10n.chatTakePhoto,
              ),
              row(
                FileAsk.files,
                Reicons.folder,
                sheet.l10n.chatPickFromFiles,
              ),
            ],
          ),
        ),
      );
    },
  );
}

/// 按 [ask] 选一个或多个文件。相册照片压到最长边 2048，视频和「文件」里的原样。取消时返回空列表。
/// [limit] 限制相册多选张数；「文件」App 由系统选择器决定，调用方按需截断。
Future<List<XFile>> pickAskedFiles(
  FileAsk ask, {
  int limit = maxChatImages,
}) async {
  switch (ask) {
    case FileAsk.gallery:
      return pickGalleryMedia(limit: limit);
    case FileAsk.camera:
      final file = await _pick(
        ImageSource.camera,
        () => ImagePicker().pickImage(
          source: ImageSource.camera,
          maxWidth: _maxSide,
          maxHeight: _maxSide,
          imageQuality: _quality,
        ),
      );
      return file == null ? const [] : [file];
    case FileAsk.files:
      return openFiles();
  }
}

/// 相册里一次多选照片和视频。取消时返回空列表。最多 [limit] 个。
Future<List<XFile>> pickGalleryMedia({int limit = maxChatImages}) async {
  if (limit < 1) return const [];
  final files = await _pick(
    ImageSource.gallery,
    () => ImagePicker().pickMultipleMedia(
      maxWidth: _maxSide,
      maxHeight: _maxSide,
      imageQuality: _quality,
      limit: limit,
    ),
  );
  return files == null ? const [] : files.take(limit).toList();
}

/// 按扩展名认图片：对话里图片先预览、发送时再传；别的（视频、文件）选了就传。
bool isImageFile(String name) {
  final dot = name.lastIndexOf('.');
  if (dot < 0) return false;
  return const {
    'jpg',
    'jpeg',
    'png',
    'gif',
    'webp',
    'heic',
    'heif',
  }.contains(name.substring(dot + 1).toLowerCase());
}
