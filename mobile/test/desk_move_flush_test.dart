import 'dart:typed_data';

import 'package:fake_async/fake_async.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/desk/wire.dart';

void main() {
  test('move flushes in microtask without waiting for frame callback', () {
    fakeAsync((async) {
      final packets = <Uint8List>[];
      final link = DeskInputLink(onPacket: packets.add);
      var clock = Duration.zero;
      final flusher = DeskMoveFlusher(link, now: () => clock);

      link.move(1000, 2000);
      flusher.schedule();
      // 同步调用栈内尚未发出，给紧随的 scroll/buttonDown 留出合包机会
      expect(packets, isEmpty);

      // 微任务完成后零等待立刻刷出，不依赖 16ms 帧回调
      async.flushMicrotasks();
      expect(packets.length, 1);
      expect(packets.single, encodeDeskInput([DeskWireEvent.move(1000, 2000)]));
      expect(flusher.hasPendingTimer, isFalse);

      flusher.dispose();
    });
  });

  test('same synchronous stack move + scroll still merges into one packet', () {
    fakeAsync((async) {
      final packets = <Uint8List>[];
      final link = DeskInputLink(onPacket: packets.add);
      var clock = Duration.zero;
      final flusher = DeskMoveFlusher(link, now: () => clock);

      link.move(3000, 4000);
      flusher.schedule();
      link.scroll(0, -120);
      expect(packets.length, 1);

      async.flushMicrotasks();
      expect(packets.length, 1);
      final scroll = DeskWireEvent.scroll(dx: 0, dy: -120)..seq = 1;
      expect(
        packets.single,
        encodeDeskInput([DeskWireEvent.move(3000, 4000), scroll]),
      );
      expect(flusher.hasPendingTimer, isFalse);

      flusher.dispose();
    });
  });

  test('high-frequency moves within 4ms coalesce into trailing flush and dispose cancels timer', () {
    fakeAsync((async) {
      final packets = <Uint8List>[];
      final link = DeskInputLink(onPacket: packets.add);
      var clock = Duration.zero;
      final flusher = DeskMoveFlusher(link, now: () => clock);

      // t = 0ms：起手微任务直发
      link.move(100, 100);
      flusher.schedule();
      async.flushMicrotasks();
      expect(packets.length, 1);

      // t = 1ms / 2ms / 3ms：4ms 节流窗内高频移动，仅挂单个尾定时器并覆盖为最新坐标
      clock = const Duration(milliseconds: 1);
      link.move(200, 200);
      flusher.schedule();
      async.flushMicrotasks();
      expect(packets.length, 1);
      expect(flusher.hasPendingTimer, isTrue);

      clock = const Duration(milliseconds: 2);
      link.move(300, 300);
      flusher.schedule();
      async.flushMicrotasks();
      expect(packets.length, 1);

      clock = const Duration(milliseconds: 3);
      link.move(400, 400);
      flusher.schedule();
      async.flushMicrotasks();
      expect(packets.length, 1);

      // 推进至 t = 4ms：尾包发出且只含最新坐标 (400, 400)
      clock = const Duration(milliseconds: 4);
      async.elapse(const Duration(milliseconds: 3));
      expect(packets.length, 2);
      expect(packets.last, encodeDeskInput([DeskWireEvent.move(400, 400)]));
      expect(flusher.hasPendingTimer, isFalse);

      // 再次在节流窗内触发移动，随后立刻 dispose：必须取消挂起定时器且不再发出新包
      clock = const Duration(milliseconds: 5);
      link.move(500, 500);
      flusher.schedule();
      async.flushMicrotasks();
      expect(flusher.hasPendingTimer, isTrue);

      flusher.dispose();
      expect(flusher.hasPendingTimer, isFalse);
      clock = const Duration(milliseconds: 20);
      async.elapse(const Duration(milliseconds: 15));
      expect(packets.length, 2);
    });
  });
}
