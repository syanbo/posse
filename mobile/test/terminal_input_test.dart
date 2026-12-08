import 'package:flterm/flterm.dart' as vt;
// ignore: implementation_imports
import 'package:flterm/src/foundation/platform_map.dart';
// ignore: implementation_imports
import 'package:flterm/src/widgets/terminal_input_client.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  test('Android soft keyboard scanCode=0 falls back to logicalKey', () {
    // Android KeyEmbedderResponder 在 scanCode == 0 时把 keyCode 映射到 0x1100000000 扩展平面：
    // KEYCODE_DEL (67) -> 0x1100000043，无法命中 USB HID 物理键表。
    const androidDel = PhysicalKeyboardKey(0x1100000043);
    expect(keyFromPhysical(androidDel), vt.Key.unidentified);
    expect(
      resolveTerminalKey(androidDel, LogicalKeyboardKey.backspace),
      vt.Key.backspace,
    );

    const androidForwardDel = PhysicalKeyboardKey(0x1100000070);
    expect(
      resolveTerminalKey(androidForwardDel, LogicalKeyboardKey.delete),
      vt.Key.delete,
    );
    expect(
      resolveTerminalKey(
        const PhysicalKeyboardKey(0x1100000042),
        LogicalKeyboardKey.enter,
      ),
      vt.Key.enter,
    );
    expect(
      resolveTerminalKey(
        const PhysicalKeyboardKey(0x110000003d),
        LogicalKeyboardKey.tab,
      ),
      vt.Key.tab,
    );
    expect(
      resolveTerminalKey(
        const PhysicalKeyboardKey(0x110000006f),
        LogicalKeyboardKey.escape,
      ),
      vt.Key.escape,
    );
    expect(
      resolveTerminalKey(
        const PhysicalKeyboardKey(0x1100000015),
        LogicalKeyboardKey.arrowLeft,
      ),
      vt.Key.arrowLeft,
    );
    expect(
      resolveTerminalKey(
        const PhysicalKeyboardKey(0x110000001d),
        LogicalKeyboardKey.keyA,
      ),
      vt.Key.a,
    );

    // 系统键与 Shift 派生符号不参与逻辑键回退，避免误吞音量/返回键或在 Kitty 协议下错标底键。
    expect(
      resolveTerminalKey(
        const PhysicalKeyboardKey(0x1100000018),
        LogicalKeyboardKey.audioVolumeUp,
      ),
      vt.Key.unidentified,
    );
    expect(
      resolveTerminalKey(
        const PhysicalKeyboardKey(0x1100000004),
        LogicalKeyboardKey.goBack,
      ),
      vt.Key.unidentified,
    );
    expect(
      resolveTerminalKey(
        const PhysicalKeyboardKey(0x110000004d),
        const LogicalKeyboardKey(0x40), // '@'
      ),
      vt.Key.unidentified,
    );
  });

  test('valid physicalKey still takes precedence over logicalKey', () {
    expect(
      resolveTerminalKey(PhysicalKeyboardKey.keyQ, LogicalKeyboardKey.keyA),
      vt.Key.q,
    );
    expect(
      resolveTerminalKey(
        PhysicalKeyboardKey.backspace,
        LogicalKeyboardKey.delete,
      ),
      vt.Key.backspace,
    );
  });

  test('TerminalInputClient restores sentinel when composition clears buffer', () {
    final client = TerminalInputClient();
    final deletes = <int>[];
    final preedits = <String>[];
    client
      ..onDelete = deletes.add
      ..onPreeditChanged = preedits.add;

    // 模拟拼音组字后，输入法一次删光组合串并连带把哨兵空格删掉。
    client.updateEditingValueWithDeltas([
      const TextEditingDeltaInsertion(
        oldText: ' ',
        textInserted: 'a',
        insertionOffset: 1,
        selection: TextSelection.collapsed(offset: 2),
        composing: TextRange(start: 1, end: 2),
      ),
    ]);
    expect(preedits, ['a']);

    client.updateEditingValueWithDeltas([
      const TextEditingDeltaDeletion(
        oldText: ' a',
        deletedRange: TextRange(start: 0, end: 2),
        selection: TextSelection.collapsed(offset: 0),
        composing: TextRange.empty,
      ),
    ]);
    expect(preedits, ['a', '']);
    expect(deletes, isEmpty);
    expect(client.currentTextEditingValue.text, ' ');
    expect(
      client.currentTextEditingValue.selection,
      const TextSelection.collapsed(offset: 1),
    );

    // 哨兵已复位，后续按退格应正常触发删除。
    client.updateEditingValueWithDeltas([
      const TextEditingDeltaDeletion(
        oldText: ' ',
        deletedRange: TextRange(start: 0, end: 1),
        selection: TextSelection.collapsed(offset: 0),
        composing: TextRange.empty,
      ),
    ]);
    expect(deletes, [1]);
  });

  test('TerminalInputClient restores sentinel after non-text cursor move to 0', () {
    final client = TerminalInputClient();
    final deletes = <int>[];
    client.onDelete = deletes.add;

    client.updateEditingValueWithDeltas([
      const TextEditingDeltaNonTextUpdate(
        oldText: ' ',
        selection: TextSelection.collapsed(offset: 0),
        composing: TextRange.empty,
      ),
    ]);
    expect(client.currentTextEditingValue.text, ' ');
    expect(
      client.currentTextEditingValue.selection,
      const TextSelection.collapsed(offset: 1),
    );

    client.updateEditingValueWithDeltas([
      const TextEditingDeltaDeletion(
        oldText: ' ',
        deletedRange: TextRange(start: 0, end: 1),
        selection: TextSelection.collapsed(offset: 0),
        composing: TextRange.empty,
      ),
    ]);
    expect(deletes, [1]);
  });

  testWidgets(
    'TerminalInputClient does not ping-pong setEditingState on affinity or collapsed composing',
    (tester) async {
      final calls = <String>[];
      tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
        SystemChannels.textInput,
        (call) async {
          calls.add(call.method);
          return null;
        },
      );
      addTearDown(() {
        tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
          SystemChannels.textInput,
          null,
        );
      });

      final client = TerminalInputClient()..viewId = 0;
      client.attach();
      calls.clear();

      // 仅 affinity 和 collapsed composing 不同，文本与选区偏移仍对齐哨兵：不应回发 setEditingState。
      client.updateEditingValueWithDeltas([
        const TextEditingDeltaNonTextUpdate(
          oldText: ' ',
          selection: TextSelection.collapsed(
            offset: 1,
            affinity: TextAffinity.upstream,
          ),
          composing: TextRange.collapsed(1),
        ),
      ]);
      expect(calls, isEmpty);

      // 选区偏移偏离到 0 时，才回发一次 setEditingState 复位哨兵。
      client.updateEditingValueWithDeltas([
        const TextEditingDeltaNonTextUpdate(
          oldText: ' ',
          selection: TextSelection.collapsed(offset: 0),
          composing: TextRange.empty,
        ),
      ]);
      expect(calls, ['TextInput.setEditingState']);

      // 即使外部另建连接使旧连接 detached，再收到 delta 也不得触发 assert(attached) 崩溃。
      final other = TerminalInputClient()..viewId = 0;
      other.attach();
      calls.clear();
      expect(
        () => client.updateEditingValueWithDeltas([
          const TextEditingDeltaNonTextUpdate(
            oldText: ' ',
            selection: TextSelection.collapsed(offset: 0),
            composing: TextRange.empty,
          ),
        ]),
        returnsNormally,
      );
      expect(calls, isEmpty);

      other.detach();
      client.detach();
    },
  );

  testWidgets(
    'TerminalInputClient enables suggestions to avoid Android visiblePassword secure keyboard',
    (tester) async {
      Map<String, dynamic>? setClientConfig;
      tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
        SystemChannels.textInput,
        (call) async {
          if (call.method == 'TextInput.setClient') {
            final args = call.arguments as List<dynamic>;
            setClientConfig = Map<String, dynamic>.from(args[1] as Map);
          }
          return null;
        },
      );
      addTearDown(() {
        tester.binding.defaultBinaryMessenger.setMockMethodCallHandler(
          SystemChannels.textInput,
          null,
        );
      });

      final client = TerminalInputClient()..viewId = 0;
      client.attach();
      expect(setClientConfig, isNotNull);
      expect(setClientConfig!['enableSuggestions'], isTrue);
      expect(setClientConfig!['obscureText'], isFalse);
      final inputType = Map<String, dynamic>.from(
        setClientConfig!['inputType'] as Map,
      );
      expect(inputType['name'], isNot('TextInputType.visiblePassword'));
      client.detach();
    },
  );

  test(
    'TerminalInputClient commits full prefix when exiting composition via prefix-extending insertion or partial replacement',
    () {
      final client = TerminalInputClient();
      final committed = <String>[];
      final preedits = <String>[];
      client
        ..onTextCommitted = committed.add
        ..onPreeditChanged = preedits.add;

      // 场景 1：输入 'gi' 进入组合态，点击候选 'github' 时 Flutter 发增量 Insertion('thub') 并退出组合。
      client.updateEditingValueWithDeltas([
        const TextEditingDeltaInsertion(
          oldText: ' ',
          textInserted: 'gi',
          insertionOffset: 1,
          selection: TextSelection.collapsed(offset: 3),
          composing: TextRange(start: 1, end: 3),
        ),
      ]);
      expect(preedits, ['gi']);
      expect(committed, isEmpty);

      client.updateEditingValueWithDeltas([
        const TextEditingDeltaInsertion(
          oldText: ' gi',
          textInserted: 'thub',
          insertionOffset: 3,
          selection: TextSelection.collapsed(offset: 7),
          composing: TextRange.empty,
        ),
      ]);
      expect(committed, ['github']);
      expect(preedits, ['gi', '']);
      expect(client.currentTextEditingValue.text, ' ');

      // 场景 2：输入 'hello' 进入组合态，按空格提交时 Flutter 发 Insertion(' ') 并退出组合。
      committed.clear();
      preedits.clear();
      client.updateEditingValueWithDeltas([
        const TextEditingDeltaInsertion(
          oldText: ' ',
          textInserted: 'hello',
          insertionOffset: 1,
          selection: TextSelection.collapsed(offset: 6),
          composing: TextRange(start: 1, end: 6),
        ),
      ]);
      client.updateEditingValueWithDeltas([
        const TextEditingDeltaInsertion(
          oldText: ' hello',
          textInserted: ' ',
          insertionOffset: 6,
          selection: TextSelection.collapsed(offset: 7),
          composing: TextRange.empty,
        ),
      ]);
      expect(committed, ['hello ']);
      expect(preedits, ['hello', '']);

      // 场景 3：局部替换退出组合态（'preabc' 中仅替换 'abc' 为 'xyz'）须完整提交 'prexyz'。
      committed.clear();
      preedits.clear();
      client.updateEditingValueWithDeltas([
        const TextEditingDeltaInsertion(
          oldText: ' ',
          textInserted: 'preabc',
          insertionOffset: 1,
          selection: TextSelection.collapsed(offset: 7),
          composing: TextRange(start: 1, end: 7),
        ),
      ]);
      client.updateEditingValueWithDeltas([
        const TextEditingDeltaReplacement(
          oldText: ' preabc',
          replacementText: 'xyz',
          replacedRange: TextRange(start: 4, end: 7),
          selection: TextSelection.collapsed(offset: 7),
          composing: TextRange.empty,
        ),
      ]);
      expect(committed, ['prexyz']);
      expect(preedits, ['preabc', '']);
    },
  );

  test(
    'TerminalInputClient takeComposition and discardComposition clear preedit and restore sentinel',
    () {
      final client = TerminalInputClient();
      final preedits = <String>[];
      client.onPreeditChanged = preedits.add;

      expect(client.takeComposition(), '');

      client.updateEditingValueWithDeltas([
        const TextEditingDeltaInsertion(
          oldText: ' ',
          textInserted: 'Do',
          insertionOffset: 1,
          selection: TextSelection.collapsed(offset: 3),
          composing: TextRange(start: 1, end: 3),
        ),
      ]);
      expect(preedits, ['Do']);
      expect(client.takeComposition(), 'Do');
      expect(preedits, ['Do', '']);
      expect(client.hasActiveComposition, isFalse);
      expect(client.currentTextEditingValue.text, ' ');

      preedits.clear();
      client.updateEditingValueWithDeltas([
        const TextEditingDeltaInsertion(
          oldText: ' ',
          textInserted: 'rm',
          insertionOffset: 1,
          selection: TextSelection.collapsed(offset: 3),
          composing: TextRange(start: 1, end: 3),
        ),
      ]);
      client.discardComposition();
      expect(preedits, ['rm', '']);
      expect(client.hasActiveComposition, isFalse);
      expect(client.currentTextEditingValue.text, ' ');
      expect(client.takeComposition(), '');
    },
  );
}
