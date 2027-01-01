import 'dart:convert';
import 'dart:async';
import 'dart:typed_data';

import 'package:file_selector/file_selector.dart';
import 'package:crypto/crypto.dart';
import 'package:shared_preferences/shared_preferences.dart';

import '../app_state.dart';
import '../protocol/rpc.dart';
import 'models.dart';

/// 讨论附件上传被用户主动取消时抛出，用于与网络异常区分并触发服务端暂存清理。
class DiscussionUploadCancelled implements Exception {
  const DiscussionUploadCancelled();

  @override
  String toString() => 'discussion upload cancelled';
}

/// 服务端交接或重启期间返回的临时错误：此时保留本地续传索引，不中止服务端暂存。
bool _discUploadTransient(RpcException error) =>
    error.code == 'busy' || error.code == 'restarting';

/// 仅在用户主动取消或明确不可恢复的业务错误时中止服务端暂存；
/// 断连、超时、交接/重启中及结果未知异常一律保留暂存以支持断点续传。
bool discUploadShouldAbort(Object error) {
  if (error is DiscussionUploadCancelled) return true;
  if (error is TimeoutException) return false;
  if (error is RpcException) {
    if (discResultUnknown(error) || _discUploadTransient(error)) return false;
    if (error.code == 'upload_expired') return false;
    return true;
  }
  return false;
}

class DiscussionApi {
  DiscussionApi(this.model) : computer = model.activeId;
  final PosseAppModel model;
  final String? computer;
  final _resumable = <String, String>{};
  static const _maxResumable = 32;

  bool get connected =>
      computer != null && computer == model.activeId && model.rpc != null;

  void _rememberResumable(String key, String staged) {
    _resumable.remove(key);
    _resumable[key] = staged;
    while (_resumable.length > _maxResumable) {
      _resumable.remove(_resumable.keys.first);
    }
  }

  Future<DiscJson> call(String method, DiscJson params) =>
      callRpc('discussion.$method', params, timeout: Duration(minutes: method == 'post' ? 11 : 2));

  Future<DiscJson> callRpc(
    String method,
    DiscJson params, {
    Duration timeout = const Duration(minutes: 2),
  }) async {
    final rpc = model.rpc;
    if (!connected || rpc == null) {
      throw RpcException('closed', 'connection closed');
    }
    final result = await rpc.call(method, params, timeout: timeout);
    if (computer != model.activeId) {
      throw RpcException('closed', 'connection closed');
    }
    return result;
  }

  Future<DiscJson> upload(
    XFile file,
    void Function(double) progress, {
    String? staged,
    void Function(String staged)? onStaged,
    bool Function()? isCancelled,
    bool Function()? keepResumable,
  }) async {
    final size = await file.length();
    if (size > 20 * 1024 * 1024) {
      throw RpcException('discussion_file_large', '');
    }
    var name = file.name;
    if (name.toLowerCase().endsWith('.png') && size >= 3) {
      final header = await file
          .openRead(0, 3)
          .expand((chunk) => chunk)
          .toList();
      // Android 相册压缩可能生成 JPEG，却保留原 PNG 文件名。
      if (header[0] == 0xff && header[1] == 0xd8 && header[2] == 0xff) {
        name = '${name.substring(0, name.length - 4)}.jpg';
      }
    }
    final sha = (await sha256.bind(file.openRead()).first).toString();
    final resumeKey = '$name:$size:$sha';
    var id = (staged != null && staged.isNotEmpty)
        ? staged
        : (_resumable[resumeKey] ?? '');
    var offset = 0;
    var alreadyReady = false;
    var committedName = name;

    // 恢复同一文件上传前先查询服务端已落盘偏移量，避免从头重传
    if (id.isNotEmpty) {
      if (isCancelled?.call() == true) {
        _resumable.remove(resumeKey);
        try {
          await call('upload.abort', {'staged': id});
        } catch (_) {}
        throw const DiscussionUploadCancelled();
      }
      try {
        final status = await call('upload.status', {'staged': id});
        final serverOffset = discInt(status, 'offset');
        final serverSize = discInt(status, 'size');
        if (serverSize == size && serverOffset >= 0 && serverOffset <= size) {
          offset = serverOffset;
          alreadyReady = status['ready'] == true;
          final serverName = discText(status, 'name');
          if (serverName.isNotEmpty) committedName = serverName;
        } else {
          final staleId = id;
          _resumable.remove(resumeKey);
          id = '';
          try {
            await call('upload.abort', {'staged': staleId});
          } catch (_) {}
        }
      } on RpcException catch (e) {
        if (discResultUnknown(e) || _discUploadTransient(e)) rethrow;
        // 暂存已过期、旧服务端不支持 status 或业务拒绝时回退重新 begin
        _resumable.remove(resumeKey);
        id = '';
      }
    }

    if (id.isEmpty) {
      if (isCancelled?.call() == true) {
        throw const DiscussionUploadCancelled();
      }
      final begun = await call('upload.begin', {'name': name, 'size': size});
      id = discText(begun, 'staged');
      offset = 0;
    }

    if (id.isNotEmpty) {
      _rememberResumable(resumeKey, id);
      onStaged?.call(id);
    }

    if (alreadyReady) {
      if (keepResumable?.call() != true) {
        _resumable.remove(resumeKey);
      }
      progress(1);
      return {
        'staged': id,
        'name': committedName,
        'size': size,
        'sha': sha,
      };
    }

    try {
      if (offset > 0) {
        progress(size == 0 ? 1 : offset / size);
      }
      if (offset < size) {
        await for (final chunk in file.openRead(offset)) {
          for (var start = 0; start < chunk.length; start += 256 * 1024) {
            if (isCancelled?.call() == true) {
              throw const DiscussionUploadCancelled();
            }
            final end = (start + 256 * 1024).clamp(0, chunk.length);
            final part = chunk.sublist(start, end);
            final params = {
              'staged': id,
              'offset': offset,
              'content': base64Encode(part),
            };
            try {
              await call('upload.chunk', params);
            } on TimeoutException {
              if (!connected) rethrow;
              await call('upload.chunk', params);
            }
            offset += part.length;
            progress(size == 0 ? 1 : offset / size);
          }
        }
      }
      if (isCancelled?.call() == true) {
        throw const DiscussionUploadCancelled();
      }
      DiscJson result;
      try {
        result = await call('upload.commit', {'staged': id});
      } on TimeoutException {
        if (!connected) rethrow;
        result = await call('upload.commit', {'staged': id});
      }
      if (keepResumable?.call() != true) {
        _resumable.remove(resumeKey);
      }
      progress(1);
      result['sha'] = sha;
      return result;
    } catch (e) {
      if (discUploadShouldAbort(e)) {
        _resumable.remove(resumeKey);
        try {
          await call('upload.abort', {'staged': id});
        } catch (_) {}
      } else if (e is RpcException && e.code == 'upload_expired') {
        _resumable.remove(resumeKey);
      }
      rethrow;
    }
  }

  Future<Uint8List> download(
    String room,
    String message,
    String attachment, {
    bool report = false,
    String? queueId,
    String? recalledToken,
  }) async {
    final bytes = BytesBuilder(copy: false);
    final useRecall = recalledToken != null && recalledToken.isNotEmpty;
    final useQueue = !useRecall && queueId != null && queueId.isNotEmpty;
    while (true) {
      final result = await call(report ? 'report.read' : 'attachment.read', {
        'discussion': room,
        if (useRecall)
          'recalledToken': recalledToken
        else if (useQueue)
          'queueId': queueId
        else
          'message': message,
        'attachment': attachment,
        'offset': bytes.length,
      });
      final part = rpcBytes(result['content']);
      bytes.add(part);
      if (bytes.length >= discInt(result, 'size')) return bytes.takeBytes();
      if (part.isEmpty || bytes.length > 20 * 1024 * 1024) {
        throw RpcException('discussion_download', '');
      }
    }
  }
}

/// 请求失败时说不准电脑做了没有（断线、超时、电脑内部出错，或电脑明说结果未知）：
/// 这时要用同一个请求 ID 原样重试；其余是电脑明确拒绝了，什么都没做，可以改了再发。
bool discResultUnknown(Object error) {
  if (error is! RpcException) return true;
  return ['closed', 'timeout', 'internal_error'].contains(error.code) ||
      discMap(error.data)['unknown'] == true;
}

/// 手机的草稿和已读独立保存，不修改桌面窗口的 ui.json。
class DiscussionStorage {
  DiscussionStorage(this.computer, this.room);
  final String computer;
  final String room;
  String get key =>
      'posse.discussion.${base64UrlEncode(utf8.encode('$computer/$room'))}';
  Future<DiscJson> read() async {
    final prefs = await SharedPreferences.getInstance();
    try {
      return discMap(jsonDecode(prefs.getString(key) ?? '{}'));
    } catch (_) {
      return {};
    }
  }

  Future<void> write(DiscJson value) async {
    final prefs = await SharedPreferences.getInstance();
    await prefs.setString(key, jsonEncode(value));
  }
}

class DiscThumb {
  DiscThumb(this.bytes, this.width, this.height);
  final Uint8List bytes;
  final int width, height;
}

/// 讨论页里图片附件的缩略图：只留最近的几十张，同一张只要一次。
/// 旧电脑没有缩略图接口、图片还没同步到、解不开时给 null，消息里换成文件条。
class DiscThumbs {
  DiscThumbs(this.api);
  final DiscussionApi api;
  static const keep = 40;
  final _cache = <String, Future<DiscThumb?>>{};

  Future<DiscThumb?> get(
    String room,
    String message,
    String attachment, {
    String? queueId,
    String? recalledToken,
  }) {
    final useRecall = recalledToken != null && recalledToken.isNotEmpty;
    final useQueue = !useRecall && queueId != null && queueId.isNotEmpty;
    final scope = useRecall
        ? 'r:$recalledToken'
        : (useQueue ? 'q:$queueId' : 'm:$message');
    final key = '$scope/$attachment';
    final hit = _cache.remove(key);
    if (hit != null) return _cache[key] = hit;
    final next = _load(
      room,
      message,
      attachment,
      queueId: useQueue ? queueId : null,
      recalledToken: useRecall ? recalledToken : null,
    );
    _cache[key] = next;
    while (_cache.length > keep) {
      _cache.remove(_cache.keys.first);
    }
    // 一时没取到（断线、还没同步）的不留，下次进来再试
    next.then((v) {
      if (v == null) _cache.remove(key);
    });
    return next;
  }

  Future<DiscThumb?> _load(
    String room,
    String message,
    String attachment, {
    String? queueId,
    String? recalledToken,
  }) async {
    try {
      final r = await api.call('attachment.thumb', {
        'discussion': room,
        if (recalledToken != null && recalledToken.isNotEmpty)
          'recalledToken': recalledToken
        else if (queueId != null && queueId.isNotEmpty)
          'queueId': queueId
        else
          'message': message,
        'attachment': attachment,
      });
      final bytes = rpcBytes(r['content']);
      if (bytes.isEmpty) return null;
      return DiscThumb(bytes, discInt(r, 'width'), discInt(r, 'height'));
    } catch (_) {
      return null;
    }
  }
}
