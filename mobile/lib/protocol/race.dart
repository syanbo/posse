import 'dart:async';

/// 取消一个还没完成的握手。取消是协作的：尝试方要自己关掉套接字。
class CancelToken {
  bool _cancelled = false;
  bool get cancelled => _cancelled;
  final _listeners = <void Function()>[];

  void onCancel(void Function() fn) {
    if (_cancelled) {
      fn();
    } else {
      _listeners.add(fn);
    }
  }

  void removeListener(void Function() fn) => _listeners.remove(fn);

  void cancel() {
    if (_cancelled) return;
    _cancelled = true;
    final copy = List<void Function()>.of(_listeners);
    _listeners.clear();
    for (final fn in copy) {
      fn();
    }
  }
}

class RaceCancelled implements Exception {
  const RaceCancelled();
}

class RaceResult<T> {
  const RaceResult(this.url, this.value);
  final String url;
  final T value;
}

/// 并发握手，先成功的留下，其余取消。晚到的成功交给 [abandon]。
/// 全部失败时交出最后一个错误；[decisive] 认出的错误（换哪个地址答案都一样）立刻交出、其余取消，
/// 不等不通的地址超时把它盖掉。
Future<RaceResult<T>> raceEndpoints<T>({
  required List<String> urls,
  required Future<T> Function(String url, CancelToken cancel) attempt,
  required Future<void> Function(T value) abandon,
  bool Function(Object error)? decisive,
  bool Function(Object error)? preserveError,
}) {
  if (urls.isEmpty) {
    throw StateError('no endpoints');
  }
  final completer = Completer<RaceResult<T>>();
  final tokens = [for (final _ in urls) CancelToken()];
  var pending = urls.length;
  var won = false;
  Object? lastError;
  Object? preferredError;

  for (var i = 0; i < urls.length; i++) {
    final token = tokens[i];
    final url = urls[i];
    attempt(url, token)
        .then<void>((value) async {
          if (won || token.cancelled) {
            await abandon(value);
            return;
          }
          won = true;
          for (final other in tokens) {
            if (!identical(other, token)) other.cancel();
          }
          if (!completer.isCompleted) {
            completer.complete(RaceResult(url, value));
          }
        })
        .catchError((Object error) {
          lastError = error;
          if (preferredError == null && (preserveError?.call(error) ?? false)) {
            preferredError = error;
          }
          pending--;
          if (!won &&
              !completer.isCompleted &&
              (decisive?.call(error) ?? false)) {
            for (final other in tokens) {
              other.cancel();
            }
            completer.completeError(error);
            return;
          }
          if (!won && pending == 0 && !completer.isCompleted) {
            completer.completeError(
              preferredError ?? lastError ?? StateError('all endpoints failed'),
            );
          }
        });
  }
  return completer.future;
}

/// 第一次签名只是当前网络，不算切换；签名变了才重连。
class NetworkGate {
  String? _last;

  bool shouldReconnect(String signature) {
    if (signature == _last) return false;
    final first = _last == null;
    _last = signature;
    return !first;
  }
}
