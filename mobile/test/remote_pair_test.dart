import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/host/remote_pair.dart';
import 'package:posse_mobile/host/remote_pair_sheet.dart';
import 'package:posse_mobile/l10n/l10n.dart';
import 'package:posse_mobile/protocol/e2ee.dart';
import 'package:posse_mobile/protocol/pairing.dart';
import 'package:posse_mobile/protocol/quic_socket.dart';
import 'package:posse_mobile/protocol/race.dart';
import 'package:posse_mobile/protocol/socket.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/workspace/workspace.dart';

final _zh = lookupAppLocalizations(const Locale('zh'));
final _en = lookupAppLocalizations(const Locale('en'));

String _makeOfferCode({
  required String publicKeyB64,
  required String endpoint,
  String token = 'tok-1',
  List<String>? endpoints,
}) {
  final payload = <String, Object?>{
    'v': 2,
    'endpoint': endpoint,
    'endpoints': ?endpoints,
    'deviceToken': token,
    'publicKeyB64': publicKeyB64,
  };
  final raw = base64Url.encode(utf8.encode(jsonEncode(payload))).replaceAll('=', '');
  return 'orca://pair?code=$raw';
}

typedef _RpcResponder = Future<void> Function(
  String id,
  String method,
  Map<String, Object?> params,
  Future<void> Function(Map<String, Object?> reply) send,
);

/// 轻量级内存 E2EE 假桌面端，支持普通 RPC 回复与流式帧推送。
Future<void> _serveFakeDesktop(
  ByteSocket host,
  KeyPair hostKeys,
  String expectedToken, {
  _RpcResponder? onRequest,
  bool rejectAuth = false,
}) async {
  final reader = SocketReader(host.events);
  try {
    final helloEv = await reader.next(CancelToken());
    final helloMap =
        (jsonDecode(utf8.decode(helloEv.bytes)) as Map).cast<String, Object?>();
    final clientPub = base64Decode(helloMap['clientPublicKeyB64'] as String);
    final clientNonce = base64Decode(helloMap['clientNonceB64'] as String);
    final ctx = (helloMap['context'] as Map).cast<String, Object?>();
    final hello = Hello(
      clientPublicKey: clientPub,
      clientNonce: clientNonce,
      context: HelloContext(
        protocol: ctx['protocol'] as String,
        initiator: ctx['initiator'] as String,
        responder: ctx['responder'] as String,
        transport: ctx['transport'] as String,
      ),
    );
    final desktopNonce = randomBytes(32);
    final ready = Ready(
      desktopPublicKey: hostKeys.publicKey,
      desktopNonce: desktopNonce,
      clientNonce: clientNonce,
      context: hello.context,
    );
    await host.sendText(jsonEncode(ready.toJson()));

    final session = deriveSession(
      shared: beforeNm(clientPub, hostKeys.secretKey),
      transcript: encodeTranscript(hello, ready),
      clientNonce: clientNonce,
      desktopNonce: desktopNonce,
    );

    Future<void> sendJson(Map<String, Object?> msg) async {
      final sealed = session.seal(
        utf8.encode(jsonEncode(msg)),
        direction: dirDesktopToMobile,
        kind: kindText,
      );
      await host.sendBinary(sealed);
    }

    final authEv = await reader.next(CancelToken());
    final (_, authPlain) = session.openMessage(
      authEv.bytes,
      binary: authEv.binary,
      direction: dirMobileToDesktop,
    );
    final auth = jsonDecode(utf8.decode(authPlain)) as Map;
    if (rejectAuth || auth['deviceToken'] != expectedToken) {
      await sendJson({'type': 'e2ee_error', 'v': 2, 'error': 'rejected'});
      return;
    }
    await sendJson({'type': 'e2ee_authenticated', 'v': 2});

    while (true) {
      final ev = await reader.next(CancelToken());
      final (_, plain) = session.openMessage(
        ev.bytes,
        binary: ev.binary,
        direction: dirMobileToDesktop,
      );
      final req = (jsonDecode(utf8.decode(plain)) as Map).cast<String, Object?>();
      final id = req['id'] as String;
      final method = req['method'] as String;
      final params = (req['params'] as Map?)?.cast<String, Object?>() ?? const {};
      if (onRequest != null) {
        await onRequest(id, method, params, sendJson);
      } else {
        await _defaultReply(id, method, sendJson);
      }
    }
  } catch (_) {
  } finally {
    await reader.cancel();
  }
}

Future<void> _defaultReply(
  String id,
  String method,
  Future<void> Function(Map<String, Object?> reply) send,
) async {
  switch (method) {
    case 'runtime.clientCapabilities.update':
      await send({'id': id, 'ok': true, 'result': <String, Object?>{}});
    case 'status.get':
      await send({
        'id': id,
        'ok': true,
        'result': {
          'protocolVersion': 3,
          'machineName': 'Posse RemoteBox',
          'hostPlatform': 'linux',
          'hostArch': 'amd64',
          'hostEdition': 'headless',
          'hostManaged': true,
          'posseVersion': '0.1.56',
          'capabilities': <String>[],
          'hostCapabilities': <String>['memory', 'autostart'],
        },
      });
    case 'worktree.list':
      await send({'id': id, 'ok': true, 'result': {'worktrees': <Object?>[]}});
    case 'posse.agents':
      await send({'id': id, 'ok': true, 'result': {'agents': <String>[]}});
    case 'posse.quic':
      await send({'id': id, 'ok': true, 'result': {'port': 0}});
    default:
      await send({
        'id': id,
        'ok': false,
        'error': {'code': 'method_not_found', 'message': 'unknown $method'},
      });
  }
}

void main() {
  test('relay placeholder endpoint parses without dialUrls and formats cleanly', () {
    final key = b64(repeated(7, 32));
    final code = _makeOfferCode(
      publicKeyB64: key,
      endpoint: relayPlaceholderEndpoint,
    );
    final offer = PairingOffer.parse(code);
    expect(offer.endpoint, relayPlaceholderEndpoint);
    expect(offer.dialUrls, isEmpty);

    final computer = SavedComputer(
      id: computerId(offer),
      code: code,
      name: 'Cloud GPU',
    );
    expect(computerEndpoint(computer, _zh), _zh.homeAddressRelay);
    expect(computerEndpoint(computer, _en), _en.homeAddressRelay);

    final unnamed = SavedComputer(id: computerId(offer), code: code);
    final model = PosseAppModel(store: MemoryPairingStore());
    expect(unnamed.label, isEmpty);
    expect(model.labelOf(unnamed, _zh), _zh.homeAddressRelay);
  });

  test('connectCode dials initialQuicUrls on relay-only offer and preserves _learnQuic before _remember', () async {
    final hostKeys = generateKeyPair();
    final pub = b64(hostKeys.publicKey);
    final code = _makeOfferCode(
      publicKeyB64: pub,
      endpoint: relayPlaceholderEndpoint,
      token: 'tok-relay',
    );
    final relayTokenRaw = Uint8List.fromList(List.generate(16, (i) => i + 1));
    final initialRelayUrl =
        '$quicScheme://relay.example:6789?relay=${base64Url.encode(relayTokenRaw)}';
    final learnedRelayUrl =
        '$quicScheme://100.64.0.12:6788';
    final dialed = <String>[];

    final store = MemoryPairingStore();
    final model = PosseAppModel(
      store: store,
      settingsStore: MemorySettingsStore(),
      connect: (url, cancel) async {
        dialed.add(url);
        final (client, host) = pipePair();
        unawaited(
          _serveFakeDesktop(
            host,
            hostKeys,
            'tok-relay',
            onRequest: (id, method, params, send) async {
              if (method == 'posse.quic') {
                await send({
                  'id': id,
                  'ok': true,
                  'result': {'port': 6788, 'hosts': ['100.64.0.12']},
                });
                return;
              }
              await _defaultReply(id, method, send);
            },
          ),
        );
        return client;
      },
    );

    final ok = await model.connectCode(
      code,
      initialQuicUrls: [initialRelayUrl],
      sourceHostKey: 'main-mac-key',
      sourceRemoteId: 'h_gpu',
      preferredName: 'GPU Box',
      preferredPlatform: 'linux',
      preferredEdition: 'headless',
      preferredManaged: true,
      isNewRemotePair: true,
    );
    expect(ok, isTrue);
    expect(dialed, [initialRelayUrl]);
    expect(dialed, isNot(contains(relayPlaceholderEndpoint)));

    // 给 _learnQuic 一点微任务时间完成后，持久化里的 quic 必须同时保留已验证的中转出口（防 Tailscale 未启用时冷启动无路可拨）
    await Future<void>.delayed(const Duration(milliseconds: 50));
    final reloaded = SavedComputers.decode(await store.read());
    expect(reloaded.computers, hasLength(1));
    final saved = reloaded.computers.single;
    expect(saved.sourceHostKey, 'main-mac-key');
    expect(saved.sourceRemoteId, 'h_gpu');
    expect(saved.name, isNotEmpty);
    expect(saved.quic, contains(initialRelayUrl));
    expect(saved.quic, contains(learnedRelayUrl));

    await model.disconnect();

    // 使用落盘后的记录冷启动重连（手机 Tailscale 未启用）：必须仍能通过保留的中转出口连上
    dialed.clear();
    final coldModel = PosseAppModel(
      store: store,
      settingsStore: MemorySettingsStore(),
      connect: (url, cancel) async {
        dialed.add(url);
        if (url == learnedRelayUrl) {
          throw StateError('SocketException: tailscale unreachable');
        }
        final (client, host) = pipePair();
        unawaited(_serveFakeDesktop(host, hostKeys, 'tok-relay'));
        return client;
      },
    );
    coldModel.saved = SavedComputers.decode(await store.read());
    expect(await coldModel.connectCode(coldModel.saved.computers.single.code), isTrue);
    expect(dialed, contains(initialRelayUrl));
    await coldModel.disconnect();
  });

  test('in-place refresh preserves preferences, updates id/code/tokens, and rejects key mismatch', () async {
    final hostKeys = generateKeyPair();
    final pub = b64(hostKeys.publicKey);
    final oldCode = _makeOfferCode(
      publicKeyB64: pub,
      endpoint: 'ws://192.168.1.50:6788',
      token: 'tok-old',
    );
    final newCode = _makeOfferCode(
      publicKeyB64: pub,
      endpoint: relayPlaceholderEndpoint,
      token: 'tok-new',
    );
    final wrongKey = b64(generateKeyPair().publicKey);
    final wrongCode = _makeOfferCode(
      publicKeyB64: wrongKey,
      endpoint: 'ws://192.168.1.99:6788',
      token: 'tok-wrong',
    );

    final oldId = computerId(PairingOffer.parse(oldCode));
    final relayUrl = '$quicScheme://relay.example:6789?relay=AQIDBA==';
    final declaredTokens = <List<String>>[];

    final store = MemoryPairingStore();
    final model = PosseAppModel(
      store: store,
      settingsStore: MemorySettingsStore(),
      connect: (url, cancel) async {
        final (client, host) = pipePair();
        unawaited(
          _serveFakeDesktop(
            host,
            hostKeys,
            'tok-new',
            onRequest: (id, method, params, send) async {
              if (method == 'runtime.clientCapabilities.update') {
                final phone = params['phone'];
                if (phone is Map && phone['tokens'] is List) {
                  declaredTokens.add(
                    (phone['tokens'] as List).whereType<String>().toList(),
                  );
                }
                await send({'id': id, 'ok': true, 'result': <String, Object?>{}});
                return;
              }
              await _defaultReply(id, method, send);
            },
          ),
        );
        return client;
      },
    );
    model.settings.phoneId = 'phone-abc';
    model.saved = SavedComputers(
      computers: [
        SavedComputer(
          id: oldId,
          code: oldCode,
          name: 'OldName',
          customName: 'My Lab Server',
          projectOrder: ['proj-b', 'proj-a'],
          collapsed: ['proj-a'],
          collapsedWorkspaces: ['ws-1'],
          sourceHostKey: 'main-key',
          sourceRemoteId: 'h_lab',
        ),
      ],
      active: oldId,
    );

    // 1. 公钥不匹配必须拒绝，原记录完全不动
    final badOk = await model.connectCode(
      wrongCode,
      existingComputerId: oldId,
    );
    expect(badOk, isFalse);
    expect(model.error, isA<RemoteKeyMismatchException>());
    expect(model.saved.computers.single.id, oldId);
    expect(model.saved.computers.single.code, oldCode);

    // 2. 同公钥原位刷新：endpoint 从 LAN 变为 posse://relay，保留自定义名/排序/折叠态，并仅声明新 token
    final ok = await model.connectCode(
      newCode,
      initialQuicUrls: [relayUrl],
      existingComputerId: oldId,
      sourceHostKey: 'main-key',
      sourceRemoteId: 'h_lab',
    );
    expect(ok, isTrue);
    expect(model.saved.computers, hasLength(1));
    final updated = model.saved.computers.single;
    expect(updated.id, '$pub@$relayPlaceholderEndpoint');
    expect(model.saved.active, updated.id);
    expect(updated.code, newCode);
    expect(updated.customName, 'My Lab Server');
    expect(updated.projectOrder, ['proj-b', 'proj-a']);
    expect(updated.collapsed, ['proj-a']);
    expect(updated.collapsedWorkspaces, ['ws-1']);
    expect(updated.quic, [relayUrl]);
    // _remember 后再次 declareCapabilities 应只携带新 token，促使远端自动淘汰旧 token
    await Future<void>.delayed(const Duration(milliseconds: 30));
    expect(declaredTokens.last, ['tok-new']);

    await model.disconnect();
  });

  test('new LAN remote pair retries briefly for iOS Local Network permission but stops immediately on E2EE error', () async {
    final hostKeys = generateKeyPair();
    final pub = b64(hostKeys.publicKey);
    final lanCode = _makeOfferCode(
      publicKeyB64: pub,
      endpoint: 'ws://192.168.1.88:6788',
      token: 'tok-lan',
    );
    var attempts = 0;

    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
      networkSignatures: const Stream.empty(),
      connect: (url, cancel) async {
        attempts++;
        if (attempts < 3) {
          throw StateError('SocketException: local network permission pending');
        }
        final (client, host) = pipePair();
        unawaited(_serveFakeDesktop(host, hostKeys, 'tok-lan'));
        return client;
      },
    );
    model.remoteLanConnectWindow = const Duration(seconds: 2);
    model.firstConnectRetry = const Duration(milliseconds: 20);
    // 已存在主 Mac（非首台电脑），仍应触发新远程机 LAN 重试
    model.saved = SavedComputers(
      computers: [
        SavedComputer(
          id: 'main@ws://10.0.0.1:6788',
          code: _makeOfferCode(
            publicKeyB64: b64(repeated(1, 32)),
            endpoint: 'ws://10.0.0.1:6788',
          ),
        ),
      ],
    );

    final ok = await model.connectCode(lanCode, isNewRemotePair: true);
    expect(ok, isTrue);
    expect(attempts, 3);
    await model.disconnect();

    // E2eeException 必须立刻停止重试（仅尝试 1 次）
    var authAttempts = 0;
    final model2 = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
      connect: (url, cancel) async {
        authAttempts++;
        final (client, host) = pipePair();
        unawaited(
          _serveFakeDesktop(host, hostKeys, 'tok-lan', rejectAuth: true),
        );
        return client;
      },
    );
    model2.remoteLanConnectWindow = const Duration(seconds: 2);
    model2.firstConnectRetry = const Duration(milliseconds: 20);
    model2.saved = model.saved;
    final ok2 = await model2.connectCode(lanCode, isNewRemotePair: true);
    expect(ok2, isFalse);
    expect(model2.error, isA<E2eeException>());
    expect(authAttempts, 1);
  });

  test('RemotePairJobController survives WS->QUIC RPC swap via automatic posse.remote.attach', () async {
    final mainKeys = generateKeyPair();
    final mainPub = b64(mainKeys.publicKey);
    final mainCode = _makeOfferCode(
      publicKeyB64: mainPub,
      endpoint: 'ws://10.0.0.1:6788',
      token: 'tok-main',
    );
    final remotePub = b64(repeated(5, 32));
    final remoteCode = _makeOfferCode(
      publicKeyB64: remotePub,
      endpoint: relayPlaceholderEndpoint,
      token: 'tok-remote',
    );

    var connNum = 0;
    final methodsByConn = <int, List<String>>{};
    late Future<void> Function(Map<String, Object?>) sendOnSecondConn;
    var secondStreamId = '';
    final secondAttached = Completer<void>();
    final quicTriggered = Completer<void>();

    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
      networkSignatures: const Stream.empty(),
      connect: (url, cancel) async {
        final myConn = ++connNum;
        methodsByConn[myConn] = [];
        final (client, host) = pipePair();
        unawaited(
          _serveFakeDesktop(
            host,
            mainKeys,
            'tok-main',
            onRequest: (id, method, params, send) async {
              methodsByConn[myConn]!.add(method);
              switch (method) {
                case 'status.get':
                  await send({
                    'id': id,
                    'ok': true,
                    'result': {
                      'protocolVersion': 3,
                      'machineName': 'Posse MainMac',
                      'capabilities': ['posse.remote.v1'],
                      'hostCapabilities': ['desk', 'remote'],
                    },
                  });
                case 'posse.quic':
                  // 不阻塞假桌面读循环，等配对流在 WS 建好后再返回 QUIC 地址触发 WS→QUIC 升级
                  if (myConn == 1) {
                    unawaited(
                      quicTriggered.future.then((_) async {
                        await send({
                          'id': id,
                          'ok': true,
                          'result': {'port': 6788, 'hosts': ['10.0.0.1']},
                        });
                      }),
                    );
                  } else {
                    await send({
                      'id': id,
                      'ok': true,
                      'result': {'port': 6788, 'hosts': ['10.0.0.1']},
                    });
                  }
                case 'posse.remote.list':
                  await send({
                    'id': id,
                    'ok': true,
                    'result': {
                      'hosts': [
                        {
                          'id': 'h_gpu',
                          'name': 'GPU Box',
                          'target': 'dev@gpu.local',
                        },
                      ],
                    },
                  });
                case 'posse.remote.pair':
                  await send({
                    'id': id,
                    'ok': true,
                    'streaming': true,
                    'result': {
                      'type': 'started',
                      'jobId': 'rp_swap_1',
                      'hostId': 'h_gpu',
                      'hostName': 'GPU Box',
                    },
                  });
                  await send({
                    'id': id,
                    'ok': true,
                    'streaming': true,
                    'result': {
                      'type': 'prompt',
                      'jobId': 'rp_swap_1',
                      'promptId': 'pr_secret_1',
                      'kind': 'secret',
                      'text': 'Password:',
                    },
                  });
                case 'posse.remote.attach':
                  secondStreamId = id;
                  sendOnSecondConn = send;
                  await send({
                    'id': id,
                    'ok': true,
                    'streaming': true,
                    'result': {
                      'type': 'started',
                      'jobId': 'rp_swap_1',
                      'hostId': 'h_gpu',
                      'hostName': 'GPU Box',
                    },
                  });
                  await send({
                    'id': id,
                    'ok': true,
                    'streaming': true,
                    'result': {
                      'type': 'prompt',
                      'jobId': 'rp_swap_1',
                      'promptId': 'pr_secret_1',
                      'kind': 'secret',
                      'text': 'Password:',
                    },
                  });
                  if (!secondAttached.isCompleted) secondAttached.complete();
                case 'posse.remote.authReply':
                  await send({'id': id, 'ok': true, 'result': {'ok': true}});
                  await sendOnSecondConn({
                    'id': secondStreamId,
                    'ok': true,
                    'streaming': true,
                    'result': {
                      'type': 'paired',
                      'jobId': 'rp_swap_1',
                      'hostId': 'h_gpu',
                      'hostName': 'GPU Box',
                      'remotePublicKey': remotePub,
                      'pairCode': remoteCode,
                      'endpoint': relayPlaceholderEndpoint,
                      'quic': {
                        'port': 6788,
                        'relay': 'relay.example:6789',
                        'relayToken': base64.encode(List.filled(16, 3)),
                      },
                    },
                  });
                default:
                  await _defaultReply(id, method, send);
              }
            },
          ),
        );
        return client;
      },
    );

    expect(await model.connectCode(mainCode), isTrue);
    await Future<void>.delayed(const Duration(milliseconds: 50));
    expect(model.currentRemoteSupported, isTrue);

    final ctrl = RemotePairJobController(
      model: model,
      host: const RemoteHostSummary(
        id: 'h_gpu',
        name: 'GPU Box',
        target: 'dev@gpu.local',
      ),
    );
    await ctrl.start();
    // 等待第一条连接收到 secret 提示
    for (var i = 0; i < 40 && ctrl.activePrompt == null; i++) {
      await Future<void>.delayed(const Duration(milliseconds: 10));
    }
    expect(ctrl.jobId, 'rp_swap_1');
    expect(ctrl.activePrompt?.kind, 'secret');

    // 放行 posse.quic 触发 WS→QUIC 换线，验证控制器自动在新连接上发送 posse.remote.attach 并重放提示
    quicTriggered.complete();
    await secondAttached.future.timeout(const Duration(seconds: 3));
    for (var i = 0; i < 40 && (ctrl.phase != RemotePairPhase.running || ctrl.activePrompt == null); i++) {
      await Future<void>.delayed(const Duration(milliseconds: 10));
    }
    expect(methodsByConn[2], contains('posse.remote.attach'));
    expect(ctrl.phase, RemotePairPhase.running);
    expect(ctrl.activePrompt?.promptId, 'pr_secret_1');

    // 在升级后的新连接上回复密码并收到 paired 终态
    final replied = await ctrl.replyAuth(
      promptId: 'pr_secret_1',
      accepted: true,
      answer: 's3cr3t',
    );
    expect(replied, isTrue);
    for (var i = 0; i < 40 && ctrl.phase != RemotePairPhase.paired; i++) {
      await Future<void>.delayed(const Duration(milliseconds: 10));
    }
    expect(ctrl.phase, RemotePairPhase.paired);
    expect(ctrl.result?.pairCode, remoteCode);
    expect(ctrl.result?.quicUrls, hasLength(1));

    ctrl.dispose();
    await model.disconnect();
  });

  test('remote hosts use public keys before legacy SSH provenance', () {
    final mainKey = b64(repeated(1, 32));
    final gpuKey = b64(repeated(2, 32));
    final officeKey = b64(repeated(3, 32));

    final model = PosseAppModel(store: MemoryPairingStore());
    final mainCode = _makeOfferCode(
      publicKeyB64: mainKey,
      endpoint: 'ws://10.0.0.1:6788',
    );
    final gpuCodeLan = _makeOfferCode(
      publicKeyB64: gpuKey,
      endpoint: 'ws://10.0.0.2:6788',
    );
    final gpuCodeRelay = _makeOfferCode(
      publicKeyB64: gpuKey,
      endpoint: relayPlaceholderEndpoint,
    );
    model.offer = PairingOffer.parse(mainCode);
    model.hostStatus = const HostStatusInfo(
      platform: 'darwin',
      capabilities: {'desk', 'remote'},
      serverCapabilities: {'posse.remote.v1'},
    );
    model.saved = SavedComputers(
      computers: [
        SavedComputer(
          id: computerId(PairingOffer.parse(mainCode)),
          code: mainCode,
          sourceHostKey: mainKey,
          sourceRemoteId: 'h_self',
        ),
        SavedComputer(
          id: computerId(PairingOffer.parse(gpuCodeLan)),
          code: gpuCodeLan,
          sourceHostKey: mainKey,
          sourceRemoteId: 'h_gpu_legacy',
        ),
        SavedComputer(
          id: computerId(PairingOffer.parse(gpuCodeRelay)),
          code: gpuCodeRelay,
        ),
      ],
      active: computerId(PairingOffer.parse(mainCode)),
    );
    model.remoteHosts = [
      RemoteHostSummary(
        id: 'h_gpu',
        name: 'GPU',
        target: 'root@gpu.local',
        remotePublicKey: gpuKey,
      ),
      RemoteHostSummary(
        id: 'h_office',
        name: 'Office Mac',
        target: 'dev@office.local',
        remotePublicKey: officeKey,
      ),
      const RemoteHostSummary(
        id: 'h_fresh',
        name: 'Fresh Box',
        target: 'ubuntu@fresh.local',
      ),
      const RemoteHostSummary(id: 'h_gpu_legacy', name: 'GPU', target: 'gpu'),
      RemoteHostSummary(
        id: 'h_self',
        name: 'Local',
        target: 'localhost',
        remotePublicKey: mainKey,
      ),
    ];

    final gpu = model.saved.computers[1];
    expect(model.pairedComputerForRemoteHost(model.remoteHosts[0]), same(gpu));
    expect(model.pairedComputerForRemoteHost(model.remoteHosts[3]), same(gpu));
    expect(model.pairedComputerForRemoteHost(model.remoteHosts[4]), isNull);
    expect(
      model.pairedComputerForRemoteHost(
        const RemoteHostSummary(
          id: 'h_self',
          name: 'Local',
          target: 'localhost',
        ),
      ),
      isNull,
    );
    expect(
      model.unpairedRemoteHosts.map((h) => h.id).toList(),
      ['h_office', 'h_fresh'],
    );
  });

  testWidgets('RemotePairSheet renders confirm, notify+promptDismiss, and secret prompts cleanly', (tester) async {
    final model = PosseAppModel(store: MemoryPairingStore());
    const host = RemoteHostSummary(
      id: 'h_1',
      name: 'Build Box',
      target: 'dev@build.local',
    );
    final ctrl = RemotePairJobController(model: model, host: host);
    ctrl.phase = RemotePairPhase.running;
    ctrl.activePrompt = const RemotePairPrompt(
      promptId: 'p1',
      kind: 'confirm',
      text: 'The authenticity of host build.local cannot be established.\nSHA256:abc123',
    );

    await tester.pumpWidget(
      MaterialApp(
        theme: posseTheme(Brightness.light),
        locale: const Locale('zh'),
        localizationsDelegates: AppLocalizations.localizationsDelegates,
        supportedLocales: AppLocalizations.supportedLocales,
        home: Scaffold(
          body: RemotePairSheet(
            model: model,
            host: host,
            controller: ctrl,
          ),
        ),
      ),
    );
    await tester.pump();
    expect(find.text(_zh.remotePairPromptConfirmTitle), findsOneWidget);
    expect(find.text(_zh.remotePairPromptConfirmTrust), findsOneWidget);

    // 切换到 notify（安全密钥触摸），验证无输入框、展示提示，并在 promptDismiss 清空后回到进度态
    ctrl.activePrompt = const RemotePairPrompt(
      promptId: 'p2',
      kind: 'notify',
      text: 'Confirm user presence for key ED25519-SK',
    );
    ctrl.notifyListeners();
    await tester.pump();
    expect(find.text(_zh.remotePairPromptNotifyTitle), findsOneWidget);
    expect(find.byType(TextField), findsNothing);

    ctrl.activePrompt = null;
    ctrl.stage = 'handshake';
    ctrl.notifyListeners();
    await tester.pump();
    expect(find.text(_zh.remotePairPromptNotifyTitle), findsNothing);
    expect(find.text(_zh.remotePairStageHandshake), findsOneWidget);

    // 切换到 secret（密码输入），验证存在密文输入框
    ctrl.activePrompt = const RemotePairPrompt(
      promptId: 'p3',
      kind: 'secret',
      text: 'dev@build.local password:',
    );
    ctrl.notifyListeners();
    await tester.pump();
    expect(find.text(_zh.remotePairPromptSecretTitle), findsOneWidget);
    final tf = tester.widget<TextField>(find.byType(TextField));
    expect(tf.obscureText, isTrue);

    ctrl.dispose();
  });

  test('P1-1: CancelToken cancels only pending direct connect and keeps primary Mac intact', () async {
    final mainKeys = generateKeyPair();
    final mainPub = b64(mainKeys.publicKey);
    final mainCode = _makeOfferCode(
      publicKeyB64: mainPub,
      endpoint: 'ws://10.0.0.1:6788',
      token: 'tok-main',
    );
    final remoteKeys = generateKeyPair();
    final remotePub = b64(remoteKeys.publicKey);
    final remoteCode = _makeOfferCode(
      publicKeyB64: remotePub,
      endpoint: 'ws://10.0.0.2:6788',
      token: 'tok-remote',
    );

    final releaseRemote = Completer<void>();
    final remoteStarted = Completer<void>();
    final store = MemoryPairingStore();
    final model = PosseAppModel(
      store: store,
      settingsStore: MemorySettingsStore(),
      connect: (url, cancel) async {
        if (url.contains('10.0.0.2')) {
          if (!remoteStarted.isCompleted) remoteStarted.complete();
          await releaseRemote.future;
          final (client, host) = pipePair();
          unawaited(_serveFakeDesktop(host, remoteKeys, 'tok-remote'));
          return client;
        }
        final (client, host) = pipePair();
        unawaited(_serveFakeDesktop(host, mainKeys, 'tok-main'));
        return client;
      },
    );

    expect(await model.connectCode(mainCode), isTrue);
    final mainRpc = model.rpc;
    expect(mainRpc, isNotNull);

    final cancelToken = CancelToken();
    final pendingFuture = model.connectCode(
      remoteCode,
      cancelToken: cancelToken,
      isNewRemotePair: true,
    );
    await remoteStarted.future;
    cancelToken.cancel();
    releaseRemote.complete();
    final ok = await pendingFuture;
    expect(ok, isFalse);
    // 主 Mac 连接完好无损，且被取消的远程机绝不写入 saved/store
    expect(identical(model.rpc, mainRpc), isTrue);
    expect(model.saved.computers, hasLength(1));
    expect(model.saved.computers.single.publicKeyB64, mainPub);

    await model.disconnect();
  });

  test('P1-2 & P1-3: retiring stream delivers terminal during attach, empty attach clears stale prompt, and duplicate replyAuth is ignored', () async {
    final mainKeys = generateKeyPair();
    final mainPub = b64(mainKeys.publicKey);
    final mainCode = _makeOfferCode(
      publicKeyB64: mainPub,
      endpoint: 'ws://10.0.0.1:6788',
      token: 'tok-main',
    );
    final remotePub = b64(repeated(6, 32));
    final remoteCode = _makeOfferCode(
      publicKeyB64: remotePub,
      endpoint: relayPlaceholderEndpoint,
      token: 'tok-remote-2',
    );

    var connNum = 0;
    var authReplyCalls = 0;
    final replyGate = Completer<void>();
    final quicUpgrade = Completer<void>();
    final attachStarted = Completer<void>();
    late Future<void> Function(Map<String, Object?>) sendConn1;
    var stream1Id = '';

    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
      networkSignatures: const Stream.empty(),
      connect: (url, cancel) async {
        final myConn = ++connNum;
        final (client, host) = pipePair();
        unawaited(
          _serveFakeDesktop(
            host,
            mainKeys,
            'tok-main',
            onRequest: (id, method, params, send) async {
              switch (method) {
                case 'status.get':
                  await send({
                    'id': id,
                    'ok': true,
                    'result': {
                      'protocolVersion': 3,
                      'machineName': 'Posse Main',
                      'capabilities': ['posse.remote.v1'],
                      'hostCapabilities': ['remote'],
                    },
                  });
                case 'posse.quic':
                  if (myConn == 1) {
                    unawaited(
                      quicUpgrade.future.then((_) async {
                        await send({
                          'id': id,
                          'ok': true,
                          'result': {'port': 6788, 'hosts': ['10.0.0.1']},
                        });
                      }),
                    );
                  } else {
                    await send({
                      'id': id,
                      'ok': true,
                      'result': {'port': 6788, 'hosts': ['10.0.0.1']},
                    });
                  }
                case 'posse.remote.pair':
                  stream1Id = id;
                  sendConn1 = send;
                  await send({
                    'id': id,
                    'ok': true,
                    'streaming': true,
                    'result': {'type': 'started', 'jobId': 'rp_retire'},
                  });
                  await send({
                    'id': id,
                    'ok': true,
                    'streaming': true,
                    'result': {
                      'type': 'prompt',
                      'jobId': 'rp_retire',
                      'promptId': 'pr_1',
                      'kind': 'confirm',
                      'text': 'Trust SHA256:xyz?',
                    },
                  });
                case 'posse.remote.authReply':
                  authReplyCalls++;
                  unawaited(
                    replyGate.future.then((_) async {
                      await send({'id': id, 'ok': true, 'result': {'ok': true}});
                    }),
                  );
                case 'posse.remote.attach':
                  if (!attachStarted.isCompleted) attachStarted.complete();
                  // 故意先让旧流在 attach 首帧前送出终态 paired，验证旧流保留机制能接住不丢失
                  await sendConn1({
                    'id': stream1Id,
                    'ok': true,
                    'streaming': true,
                    'result': {
                      'type': 'paired',
                      'jobId': 'rp_retire',
                      'hostId': 'h_1',
                      'hostName': 'Box',
                      'remotePublicKey': remotePub,
                      'pairCode': remoteCode,
                      'endpoint': relayPlaceholderEndpoint,
                    },
                  });
                default:
                  await _defaultReply(id, method, send);
              }
            },
          ),
        );
        return client;
      },
    );

    expect(await model.connectCode(mainCode), isTrue);
    final ctrl = RemotePairJobController(
      model: model,
      host: const RemoteHostSummary(id: 'h_1', name: 'Box', target: 'u@box'),
    );
    await ctrl.start();
    for (var i = 0; i < 40 && ctrl.activePrompt == null; i++) {
      await Future<void>.delayed(const Duration(milliseconds: 10));
    }
    expect(ctrl.activePrompt?.promptId, 'pr_1');

    // 同一提示并发调用两次 replyAuth，只允许发一次 RPC
    final r1 = ctrl.replyAuth(promptId: 'pr_1', accepted: true);
    final r2 = ctrl.replyAuth(promptId: 'pr_1', accepted: true);
    expect(await r2, isFalse);
    replyGate.complete();
    expect(await r1, isTrue);
    expect(authReplyCalls, 1);

    // 触发 WS→QUIC 换线，旧流在 attach 返回前先送出 paired，控制器必须接住
    quicUpgrade.complete();
    await attachStarted.future.timeout(const Duration(seconds: 3));
    for (var i = 0; i < 40 && ctrl.phase != RemotePairPhase.paired; i++) {
      await Future<void>.delayed(const Duration(milliseconds: 10));
    }
    expect(ctrl.phase, RemotePairPhase.paired);
    expect(ctrl.result?.pairCode, remoteCode);

    ctrl.dispose();
    await model.disconnect();
  });

  test('P1-4: missing target aborts without dialing, conflict merge preserves user-selected prefs, and store write failure aborts token revocation', () async {
    final hostKeys = generateKeyPair();
    final pub = b64(hostKeys.publicKey);
    final lanCode = _makeOfferCode(
      publicKeyB64: pub,
      endpoint: 'ws://192.168.1.5:6788',
      token: 'tok-lan',
    );
    final relayCode = _makeOfferCode(
      publicKeyB64: pub,
      endpoint: relayPlaceholderEndpoint,
      token: 'tok-relay-new',
    );
    final lanId = computerId(PairingOffer.parse(lanCode));
    final relayId = computerId(PairingOffer.parse(relayCode));

    var dialCount = 0;
    final declaredTokens = <List<String>>[];
    var failWrite = false;

    final store = _FailingPairingStore(() => failWrite);
    final model = PosseAppModel(
      store: store,
      settingsStore: MemorySettingsStore(),
      connect: (url, cancel) async {
        dialCount++;
        final (client, host) = pipePair();
        unawaited(
          _serveFakeDesktop(
            host,
            hostKeys,
            'tok-relay-new',
            onRequest: (id, method, params, send) async {
              if (method == 'runtime.clientCapabilities.update') {
                final phone = params['phone'];
                if (phone is Map && phone['tokens'] is List) {
                  declaredTokens.add(
                    (phone['tokens'] as List).whereType<String>().toList(),
                  );
                }
                await send({'id': id, 'ok': true, 'result': <String, Object?>{}});
                return;
              }
              await _defaultReply(id, method, send);
            },
          ),
        );
        return client;
      },
    );
    model.settings.phoneId = 'phone-1';
    model.saved = SavedComputers(
      computers: [
        SavedComputer(
          id: lanId,
          code: lanCode,
          customName: 'Selected LAN',
          projectOrder: ['p-selected'],
          collapsed: ['c-selected'],
        ),
        SavedComputer(
          id: relayId,
          code: _makeOfferCode(
            publicKeyB64: pub,
            endpoint: relayPlaceholderEndpoint,
            token: 'tok-relay-old',
          ),
          customName: 'Other Relay',
          projectOrder: ['p-other'],
          collapsed: ['c-other'],
        ),
      ],
      active: lanId,
    );

    // 1. 不存在的 existingComputerId 直接报 RemoteTargetMissingException，绝不拨号
    final missOk = await model.connectCode(
      relayCode,
      existingComputerId: 'nonexistent@ws://1.2.3.4:6788',
    );
    expect(missOk, isFalse);
    expect(model.error, isA<RemoteTargetMissingException>());
    expect(dialCount, 0);

    // 2. 写盘失败时回滚内存状态，且绝不再次 declareCapabilities 淘汰旧 token
    failWrite = true;
    final writeFailOk = await model.connectCode(
      relayCode,
      initialQuicUrls: const ['hquic://relay.example:6789?relay=AQID'],
      existingComputerId: lanId,
    );
    expect(writeFailOk, isFalse);
    expect(model.saved.computers, hasLength(2));
    expect(model.saved.computers.first.customName, 'Selected LAN');
    // 只有握手内初始 declareCapabilities（带上全部旧 token），没有淘汰旧 token 的二次 declare
    expect(declaredTokens.last, contains('tok-lan'));

    // 3. 写盘成功时合并目标冲突条目：保留用户选中的 lanId 的 customName/projectOrder/collapsed
    failWrite = false;
    final ok = await model.connectCode(
      relayCode,
      initialQuicUrls: const ['hquic://relay.example:6789?relay=AQID'],
      existingComputerId: lanId,
    );
    expect(ok, isTrue);
    expect(model.saved.computers, hasLength(1));
    final kept = model.saved.computers.single;
    expect(kept.id, relayId);
    expect(kept.customName, 'Selected LAN');
    expect(kept.projectOrder, ['p-selected']);
    expect(kept.collapsed, ['c-selected']);
    await model.disconnect();
  });

  test('P1-5: multi-endpoint race preserves E2eeException and foreground budget cancels hung dial', () async {
    final hostKeys = generateKeyPair();
    final wrongKeys = generateKeyPair();
    final pub = b64(hostKeys.publicKey);
    final multiCode = _makeOfferCode(
      publicKeyB64: pub,
      endpoint: 'ws://192.168.1.20:6788',
      endpoints: const ['ws://192.168.1.20:6788', 'ws://192.168.1.21:6788'],
      token: 'tok-multi',
    );

    var attempts = 0;
    final model = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
      networkSignatures: const Stream.empty(),
      connect: (url, cancel) async {
        attempts++;
        if (url.contains('1.20')) {
          // 返回错误公钥触发 E2eeException
          final (client, host) = pipePair();
          unawaited(_serveFakeDesktop(host, wrongKeys, 'tok-multi'));
          return client;
        }
        // 另一个地址稍晚报普通网络错
        await Future<void>.delayed(const Duration(milliseconds: 30));
        throw StateError('SocketException: network unreachable');
      },
    );
    model.remoteLanConnectWindow = const Duration(seconds: 2);
    model.firstConnectRetry = const Duration(milliseconds: 20);
    model.saved = SavedComputers(
      computers: [
        SavedComputer(
          id: 'main@ws://10.0.0.1:6788',
          code: _makeOfferCode(
            publicKeyB64: b64(repeated(1, 32)),
            endpoint: 'ws://10.0.0.1:6788',
          ),
        ),
      ],
    );

    final ok = await model.connectCode(multiCode, isNewRemotePair: true);
    expect(ok, isFalse);
    expect(model.error, isA<E2eeException>());
    // 只有一轮（2 个并发地址），绝不重试第二轮
    expect(attempts, 2);

    // 前台预算严格取消超时在途拨号，不让单次 500ms 挂起跨过 60ms 预算
    final sw = Stopwatch()..start();
    final model2 = PosseAppModel(
      store: MemoryPairingStore(),
      settingsStore: MemorySettingsStore(),
      connect: (url, cancel) async {
        final c = Completer<ByteSocket>();
        cancel.onCancel(() {
          if (!c.isCompleted) c.completeError(const RaceCancelled());
        });
        return c.future;
      },
    );
    model2.remoteLanConnectWindow = const Duration(milliseconds: 80);
    model2.firstConnectRetry = const Duration(milliseconds: 10);
    model2.saved = model.saved;
    final ok2 = await model2.connectCode(
      _makeOfferCode(
        publicKeyB64: pub,
        endpoint: 'ws://192.168.1.30:6788',
        token: 'tok-hang',
      ),
      isNewRemotePair: true,
    );
    sw.stop();
    expect(ok2, isFalse);
    expect(sw.elapsedMilliseconds, lessThan(400));
  });

  test('Stage4 P1-1: cancel during store.write rolls back disk and keeps primary Mac connected', () async {
    final mainKeys = generateKeyPair();
    final mainPub = b64(mainKeys.publicKey);
    final mainCode = _makeOfferCode(
      publicKeyB64: mainPub,
      endpoint: 'ws://10.0.0.1:6788',
      token: 'tok-main',
    );
    final remoteKeys = generateKeyPair();
    final remotePub = b64(remoteKeys.publicKey);
    final remoteCode = _makeOfferCode(
      publicKeyB64: remotePub,
      endpoint: 'ws://10.0.0.2:6788',
      token: 'tok-remote',
    );

    final writePaused = Completer<void>();
    final releaseWrite = Completer<void>();
    var pauseNextWrite = false;
    final store = _GatedPairingStore(
      shouldPause: () => pauseNextWrite,
      onPaused: () {
        if (!writePaused.isCompleted) writePaused.complete();
      },
      release: () => releaseWrite.future,
    );
    final model = PosseAppModel(
      store: store,
      settingsStore: MemorySettingsStore(),
      connect: (url, cancel) async {
        final (client, host) = pipePair();
        if (url.contains('10.0.0.2')) {
          unawaited(_serveFakeDesktop(host, remoteKeys, 'tok-remote'));
        } else {
          unawaited(_serveFakeDesktop(host, mainKeys, 'tok-main'));
        }
        return client;
      },
    );

    expect(await model.connectCode(mainCode), isTrue);
    final mainRpc = model.rpc;
    expect(mainRpc, isNotNull);
    expect(model.saved.computers, hasLength(1));

    // 暂停第二次写盘（写入新远程机），在写盘期间取消 CancelToken
    pauseNextWrite = true;
    final cancel = CancelToken();
    final connectFut = model.connectCode(remoteCode, cancelToken: cancel);
    await writePaused.future.timeout(const Duration(seconds: 2));
    pauseNextWrite = false;
    cancel.cancel();
    releaseWrite.complete();

    expect(await connectFut, isFalse);
    // 主 Mac 连接完好无损，内存与磁盘都只保留原来的 1 台主 Mac
    expect(identical(model.rpc, mainRpc), isTrue);
    expect(model.saved.computers, hasLength(1));
    expect(model.saved.computers.single.publicKeyB64, mainPub);
    final onDisk = SavedComputers.decode(await store.read());
    expect(onDisk.computers, hasLength(1));
    expect(onDisk.computers.single.publicKeyB64, mainPub);
    expect(onDisk.active, model.saved.computers.single.id);

    await model.disconnect();
  });

  testWidgets(
    'Stage4 P1-2: WS->QUIC attach with same promptId preserves typed password text',
    timeout: const Timeout(Duration(seconds: 15)),
    (tester) async {
      final mainKeys = generateKeyPair();
      final mainPub = b64(mainKeys.publicKey);
      final mainCode = _makeOfferCode(
        publicKeyB64: mainPub,
        endpoint: 'ws://10.0.0.1:6788',
        token: 'tok-main',
      );

      late PosseAppModel model;
      late RemotePairJobController ctrl;
      late Completer<void> quicUpgrade;
      late Completer<void> attached2;
      const host = RemoteHostSummary(id: 'h_pw', name: 'Box', target: 'u@box');

      await tester.runAsync(() async {
        var connNum = 0;
        quicUpgrade = Completer<void>();
        attached2 = Completer<void>();
        model = PosseAppModel(
          store: MemoryPairingStore(),
          settingsStore: MemorySettingsStore(),
          networkSignatures: const Stream.empty(),
          connect: (url, cancel) async {
            final myConn = ++connNum;
            final (client, hostSock) = pipePair();
            unawaited(
              _serveFakeDesktop(
                hostSock,
                mainKeys,
                'tok-main',
                onRequest: (id, method, params, send) async {
                  switch (method) {
                    case 'status.get':
                      await send({
                        'id': id,
                        'ok': true,
                        'result': {
                          'protocolVersion': 3,
                          'machineName': 'Posse Main',
                          'capabilities': ['posse.remote.v1'],
                          'hostCapabilities': ['remote'],
                        },
                      });
                    case 'posse.quic':
                      if (myConn == 1) {
                        unawaited(
                          quicUpgrade.future.then((_) async {
                            await send({
                              'id': id,
                              'ok': true,
                              'result': {
                                'port': 6788,
                                'hosts': ['10.0.0.1'],
                              },
                            });
                          }),
                        );
                      } else {
                        await send({
                          'id': id,
                          'ok': true,
                          'result': {
                            'port': 6788,
                            'hosts': ['10.0.0.1'],
                          },
                        });
                      }
                    case 'posse.remote.pair':
                      await send({
                        'id': id,
                        'ok': true,
                        'streaming': true,
                        'result': {'type': 'started', 'jobId': 'rp_pw_1'},
                      });
                      await send({
                        'id': id,
                        'ok': true,
                        'streaming': true,
                        'result': {
                          'type': 'prompt',
                          'jobId': 'rp_pw_1',
                          'promptId': 'pr_pw_1',
                          'kind': 'secret',
                          'text': 'Password:',
                        },
                      });
                    case 'posse.remote.attach':
                      await send({
                        'id': id,
                        'ok': true,
                        'streaming': true,
                        'result': {
                          'type': 'started',
                          'jobId': 'rp_pw_1',
                          'promptId': 'pr_pw_1',
                        },
                      });
                      await send({
                        'id': id,
                        'ok': true,
                        'streaming': true,
                        'result': {
                          'type': 'prompt',
                          'jobId': 'rp_pw_1',
                          'promptId': 'pr_pw_1',
                          'kind': 'secret',
                          'text': 'Password:',
                        },
                      });
                      if (!attached2.isCompleted) attached2.complete();
                    default:
                      await _defaultReply(id, method, send);
                  }
                },
              ),
            );
            return client;
          },
        );
        expect(await model.connectCode(mainCode), isTrue);
        ctrl = RemotePairJobController(model: model, host: host);
        await ctrl.start();
        for (var i = 0; i < 40 && ctrl.activePrompt == null; i++) {
          await Future<void>.delayed(const Duration(milliseconds: 10));
        }
      });

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.light),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: Scaffold(
            body: RemotePairSheet(model: model, host: host, controller: ctrl),
          ),
        ),
      );
      await tester.pump();
      expect(find.byType(TextField), findsOneWidget);

      await tester.enterText(find.byType(TextField), 'half-typed-secret');
      await tester.pump();
      expect(
        tester.widget<TextField>(find.byType(TextField)).controller?.text,
        'half-typed-secret',
      );

      // 触发 WS→QUIC 换线，服务端回放同一 promptId，已输入的密码必须保留不清空
      await tester.runAsync(() async {
        quicUpgrade.complete();
        await attached2.future.timeout(const Duration(seconds: 3));
        await Future<void>.delayed(const Duration(milliseconds: 40));
      });
      await tester.pump();
      expect(ctrl.activePrompt?.promptId, 'pr_pw_1');
      expect(
        tester.widget<TextField>(find.byType(TextField)).controller?.text,
        'half-typed-secret',
      );

      // 先卸载组件再清理真实异步连接，避免 FakeAsync 收尾挂起
      await tester.pumpWidget(const SizedBox.shrink());
      await tester.runAsync(() async {
        ctrl.dispose();
        await model.disconnect();
      });
    },
  );

  testWidgets(
    'computer sheet shows already-paired SSH hosts with label and manual sync button',
    (tester) async {
      final mainKeys = generateKeyPair();
      final idleKeys = generateKeyPair();
      final mainKeyB64 = b64(mainKeys.publicKey);
      final idleKeyB64 = b64(idleKeys.publicKey);
      final mainCode = _makeOfferCode(
        publicKeyB64: mainKeyB64,
        endpoint: 'ws://127.0.0.1:6788',
        token: 'tok-main',
      );
      final idleCode = _makeOfferCode(
        publicKeyB64: idleKeyB64,
        endpoint: 'ws://192.168.50.50:6788',
        token: 'tok-idle',
      );

      var rotated = false;
      final replacementKey = b64(generateKeyPair().publicKey);
      Future<ByteSocket> connect(String url, CancelToken cancel) async {
        final (client, hostSock) = pipePair();
        unawaited(
          _serveFakeDesktop(
            hostSock,
            mainKeys,
            'tok-main',
            onRequest: (id, method, params, reply) async {
              if (method == 'status.get') {
                await reply({
                  'id': id,
                  'ok': true,
                  'result': {
                    'protocolVersion': 3,
                    'machineName': 'Posse VPS',
                    'capabilities': ['posse.remote.v1'],
                    'hostCapabilities': ['remote'],
                  },
                });
              } else if (method == 'posse.remote.list') {
                final hosts = <Map<String, Object?>>[
                  {
                    'id': 'h_self',
                    'name': 'self-alias',
                    'target': 'localhost',
                    'remotePublicKey': mainKeyB64,
                  },
                  {'id': 'h_bwh', 'name': 'bwh', 'target': 'bwh'},
                  {'id': 'h_mini', 'name': 'pur-mac-mini', 'target': 'mac-mini'},
                  {
                    'id': 'h_idle',
                    'name': 'idle',
                    'target': 'idle',
                    'remotePublicKey': rotated ? replacementKey : idleKeyB64,
                  },
                  if (rotated)
                    {'id': 'h_new', 'name': 'new-box', 'target': 'new-box'},
                ];
                await reply({
                  'id': id,
                  'ok': true,
                  'result': {'hosts': hosts},
                });
              } else {
                await _defaultReply(id, method, reply);
              }
            },
          ),
        );
        return client;
      }

      final model = PosseAppModel(
        store: MemoryPairingStore(),
        settingsStore: MemorySettingsStore(),
        networkSignatures: const Stream.empty(),
        connect: connect,
      );
      model.saved = SavedComputers(
        computers: [
          SavedComputer(
            id: computerId(PairingOffer.parse(mainCode)),
            code: mainCode,
            name: 'VPS',
          ),
          SavedComputer(
            id: computerId(PairingOffer.parse(idleCode)),
            code: idleCode,
            name: 'SyanMacBook-Pro',
            sourceHostKey: mainKeyB64,
            sourceRemoteId: 'h_idle',
          ),
        ],
        active: computerId(PairingOffer.parse(mainCode)),
      );
      await tester.runAsync(() async {
        await model.connectCode(mainCode);
        await Future<void>.delayed(const Duration(milliseconds: 50));
      });

      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(Brightness.light),
          locale: const Locale('zh'),
          localizationsDelegates: AppLocalizations.localizationsDelegates,
          supportedLocales: AppLocalizations.supportedLocales,
          home: WorkspaceScreen(model: model),
        ),
      );
      await tester.pump();

      // 点顶栏电脑胶囊打开电脑列表弹窗
      await tester.tap(find.text('VPS').first);
      await tester.runAsync(
        () => Future<void>.delayed(const Duration(milliseconds: 50)),
      );
      await tester.pumpAndSettle();

      // 3 台 SSH 远程机全部可见，已配对的 idle 标「已配对」并带对应电脑名
      expect(find.text('bwh'), findsNWidgets(2));
      expect(find.text('pur-mac-mini'), findsOneWidget);
      expect(find.text('idle'), findsOneWidget);
      expect(
        find.text(_zh.homeHostSubtitleWithTag('idle', 'SyanMacBook-Pro')),
        findsOneWidget,
      );
      expect(find.text('self-alias'), findsNothing);
      expect(find.text(_zh.remoteHostPaired), findsOneWidget);
      expect(find.text('new-box'), findsNothing);
      final idle = model.saved.computers.singleWhere(
        (c) => c.publicKeyB64 == idleKeyB64,
      );
      expect(model.linkedRemoteHostFor(idle)?.id, 'h_idle');

      // 远端换钥与新增主机在同步后同时生效。
      rotated = true;
      await tester.tap(find.byKey(const Key('remote-hosts-sync')));
      await tester.runAsync(
        () => Future<void>.delayed(const Duration(milliseconds: 50)),
      );
      await tester.pumpAndSettle();

      expect(find.text('new-box'), findsNWidgets(2));
      expect(find.text(_zh.remoteHostPaired), findsNothing);
      expect(model.linkedRemoteHostFor(idle), isNull);

      await tester.pumpWidget(const SizedBox.shrink());
      await tester.runAsync(() => model.disconnect());
    },
  );
}

class _FailingPairingStore extends MemoryPairingStore {
  _FailingPairingStore(this.shouldFail);
  final bool Function() shouldFail;

  @override
  Future<void> write(String? data) async {
    if (shouldFail()) throw StateError('disk full');
    await super.write(data);
  }
}

class _GatedPairingStore extends MemoryPairingStore {
  _GatedPairingStore({
    required this.shouldPause,
    required this.onPaused,
    required this.release,
  });

  final bool Function() shouldPause;
  final void Function() onPaused;
  final Future<void> Function() release;

  @override
  Future<void> write(String? data) async {
    if (shouldPause()) {
      onPaused();
      await release();
    }
    await super.write(data);
  }
}
