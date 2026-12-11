import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/desk/status.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/workspace/workspace.dart';
import 'package:posse_mobile/ui/reicon.dart';

String pairCode(String key, String endpoint) {
  final json = jsonEncode({
    'deviceToken': 't',
    'endpoint': endpoint,
    'publicKeyB64': key,
    'v': 2,
  });
  return 'posse://pair?code=${base64Url.encode(utf8.encode(json))}';
}

void main() {
  test('the old single pairing code becomes the active computer', () {
    final code = pairCode('k1', 'ws://192.168.1.2:6788');
    final saved = SavedComputers.decode(code);
    expect(saved.computers, hasLength(1));
    expect(saved.active, 'k1@ws://192.168.1.2:6788');
    expect(saved.current!.label, '192.168.1.2');
  });

  test('computers round trip with names and project order', () {
    final saved = SavedComputers(
      computers: [
        SavedComputer(
          id: 'k1',
          code: pairCode('k1', 'ws://a:1'),
          name: 'MacBook',
          projectOrder: ['posse', 'Works'],
        ),
        SavedComputer(id: 'k2', code: pairCode('k2', 'ws://b:2')),
      ],
      active: 'k2',
    );
    final back = SavedComputers.decode(saved.encode());
    expect(back.computers.map((c) => c.label), ['MacBook', 'b']);
    // 旧版只按公钥存的 ID 读出来补上地址，当前选中的跟着换
    expect(back.current!.id, 'k2@ws://b:2');
    expect(back.computers.first.projectOrder, ['posse', 'Works']);
    expect(SavedComputers.decode('not json').computers, isEmpty);
  });

  test('projects follow the phone order and new ones go last', () {
    final model = PosseAppModel(store: MemoryPairingStore());
    model.saved = SavedComputers(
      computers: [
        SavedComputer(id: 'k', code: '', projectOrder: ['b', 'gone', 'a']),
      ],
      active: 'k',
    );
    expect(model.orderProjects(['a', 'b', 'c']), ['b', 'a', 'c']);
    model.setProjectOrder(['c', 'a', 'b']);
    expect(model.orderProjects(['a', 'b', 'c', 'd']), ['c', 'a', 'b', 'd']);
  });

  test('a name given on the phone wins and clearing it falls back', () {
    final model = PosseAppModel(store: MemoryPairingStore());
    final computer = SavedComputer(
      id: 'k',
      code: pairCode('k', 'ws://10.0.0.2:6788'),
      name: 'MacBook-Pro-4',
    );
    model.saved = SavedComputers(computers: [computer], active: 'k');
    model.renameComputer('k', '  公司电脑 ');
    expect(computer.label, '公司电脑');
    final back = SavedComputers.decode(model.saved.encode());
    expect(back.computers.single.label, '公司电脑');
    model.renameComputer('k', '');
    expect(computer.label, 'MacBook-Pro-4');
  });

  test('the same computer can be saved once per address', () async {
    final store = MemoryPairingStore();
    final model = PosseAppModel(store: store);
    final remote = pairCode('k', 'wss://tun.example/posse');
    final lan = pairCode('k', 'ws://192.168.1.5:6788');
    model.saved = SavedComputers(
      computers: [SavedComputer(id: 'k', code: remote, name: 'MacBook')],
    );
    // 旧版的 ID 迁移后，再存一项同一台电脑的局域网地址，两项都在
    model.saved = SavedComputers.decode(model.saved.encode());
    model.saved.computers.add(
      SavedComputer(id: 'k@ws://192.168.1.5:6788', code: lan, name: 'MacBook'),
    );
    expect(model.saved.computers.map((c) => c.id), [
      'k@wss://tun.example/posse',
      'k@ws://192.168.1.5:6788',
    ]);
    final zh = lookupAppLocalizations(const Locale('zh'));
    final en = lookupAppLocalizations(const Locale('en'));
    expect(model.computers.map((c) => model.labelOf(c, zh)), [
      'MacBook（tun.example）',
      'MacBook（192.168.1.5）',
    ]);
    // 英文界面用半角括号
    expect(model.labelOf(model.computers.last, en), 'MacBook (192.168.1.5)');
    model.renameComputer('k@ws://192.168.1.5:6788', '家里');
    expect(model.labelOf(model.computers.last, zh), '家里');
  });

  test('host metadata persists and controls desk availability and icons', () {
    final saved = SavedComputers(
      computers: [
        SavedComputer(
          id: 'k1',
          code: pairCode('k1', 'ws://100.64.0.2:6788'),
          name: 'bwh',
          platform: 'linux',
          edition: 'headless',
          managed: true,
          version: '0.1.55',
          deskAvailable: false,
        ),
        SavedComputer(
          id: 'k2',
          code: pairCode('k2', 'ws://100.64.0.3:6788'),
          name: 'pur-mac-mini',
          platform: 'darwin',
          edition: 'headless',
          managed: true,
          version: '0.1.55',
          deskAvailable: false,
        ),
        SavedComputer(
          id: 'k3',
          code: pairCode('k3', 'ws://192.168.1.9:6788'),
          name: 'MacBook',
        ),
      ],
      active: 'k1',
    );
    final back = SavedComputers.decode(saved.encode());
    expect(back.computers[0].platform, 'linux');
    expect(back.computers[0].edition, 'headless');
    expect(back.computers[0].managed, isTrue);
    expect(back.computers[0].deskAvailable, isFalse);
    expect(back.computers[2].deskAvailable, isNull);

    final model = PosseAppModel(store: MemoryPairingStore());
    model.saved = back;
    // Linux 无头节点不支持看桌面
    expect(model.currentDeskSupported, isFalse);
    // 旧版 Mac 未宣告能力时默认支持，保持向后兼容
    model.saved.active = back.computers[2].id;
    expect(model.currentDeskSupported, isTrue);
    // 实时 hostStatus 覆盖缓存状态；显式空能力数组（wire []）表示无能力，与旧服务端缺字段（null）区分。
    model.hostStatus = const HostStatusInfo(
      platform: 'darwin',
      edition: 'full',
      capabilities: <String>{},
    );
    expect(model.currentDeskSupported, isFalse);
    model.hostStatus = const HostStatusInfo(
      platform: 'darwin',
      edition: 'full',
      capabilities: null,
    );
    expect(model.currentDeskSupported, isTrue);
    model.hostStatus = const HostStatusInfo(
      platform: 'darwin',
      edition: 'headless',
      capabilities: {'memory', 'autostart'},
    );
    expect(model.currentDeskSupported, isFalse);
    model.hostStatus = const HostStatusInfo(
      platform: 'darwin',
      edition: 'full',
      capabilities: {'desk', 'memory', 'autostart'},
    );
    expect(model.currentDeskSupported, isTrue);

    final zh = lookupAppLocalizations(const Locale('zh'));
    final en = lookupAppLocalizations(const Locale('en'));
    expect(computerIcon(back.computers[0]), Reicons.server);
    expect(computerIcon(back.computers[1]), Reicons.server);
    expect(computerIcon(back.computers[2]), Reicons.laptop);
    expect(
      computerSubtitle(zh, back.computers[0], '100.64.0.2:6788'),
      'Linux · 100.64.0.2:6788',
    );
    expect(
      computerSubtitle(zh, back.computers[1], '100.64.0.3:6788'),
      '无头服务端 · 100.64.0.3:6788',
    );
    expect(
      computerSubtitle(en, back.computers[1], '100.64.0.3:6788'),
      'Headless · 100.64.0.3:6788',
    );
    expect(
      computerSubtitle(zh, back.computers[2], '192.168.1.9:6788'),
      '192.168.1.9:6788',
    );
    expect(deskFailText(zh, 'desk_unsupported'), '这台主机不支持看桌面');
    expect(
      deskFailText(en, 'desk_unsupported'),
      'Remote desktop is not available on this host',
    );
  });
}
