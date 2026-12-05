import 'package:flterm/flterm.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/terminal/term_colors.dart';
import 'package:posse_mobile/terminal/terminal.dart';
import 'package:posse_mobile/ui/theme.dart';

void main() {
  test('解析常驻进程给的终端配色', () {
    final palette = List.generate(
      16,
      (i) => '#0000${i.toRadixString(16).padLeft(2, '0')}',
    );
    final c = TermColors.parse({
      'foreground': '#ecebe8',
      'background': '#20201e',
      'palette': palette,
    });
    expect(c, isNotNull);
    expect(c!.background, const Color(0xFF20201E));
    expect(c.foreground, const Color(0xFFECEBE8));
    expect(c.palette[15], const Color(0xFF00000F));
    expect(c.cursor, isNull);
    expect(
      c,
      TermColors.parse({
        'foreground': '#ecebe8',
        'background': '#20201e',
        'palette': [...palette],
      }),
    );

    final withCursor = TermColors.parse({
      'foreground': '#ecebe8',
      'background': '#20201e',
      'palette': palette,
      'cursor': '#d97757',
    });
    expect(withCursor, isNotNull);
    expect(withCursor!.cursor, const Color(0xFFD97757));
    expect(withCursor == c, isFalse);
  });

  test('格式不对时不用', () {
    expect(TermColors.parse(null), isNull);
    expect(
      TermColors.parse({
        'foreground': '#fff',
        'background': '#000000',
        'palette': [],
      }),
      isNull,
    );
    expect(
      TermColors.parse({
        'foreground': '#ffffff',
        'background': '#000000',
        'palette': List.filled(15, '#000000'),
      }),
      isNull,
    );
  });

  test('terminalTheme 光标色同步与对比度兜底', () {
    final palette = List.filled(16, const Color(0xFF888888));
    // 无自定义光标色时沿用默认光标
    final defTheme = terminalTheme(
      PosseColors.darkColors,
      colors: TermColors(
        foreground: const Color(0xFFECEBE8),
        background: const Color(0xFF20201E),
        palette: palette,
      ),
    );
    expect(defTheme.cursor, TerminalTheme.dark().cursor);

    // 深底配亮光标（高对比度）：光标字色保持 cellBackground
    final darkCustom = terminalTheme(
      PosseColors.darkColors,
      colors: TermColors(
        foreground: const Color(0xFFECEBE8),
        background: const Color(0xFF1A1B26),
        palette: palette,
        cursor: const Color(0xFF7AA2F7),
      ),
    );
    expect(darkCustom.cursor.color?.fixedColor, const Color(0xFF7AA2F7));
    expect(darkCustom.cursor.text, const DynamicColor.cellBackground());

    // 浅底配亮琥珀光标（对比度不足 3:1）：自动回退黑色固定字色确保可读
    final lightLowContrast = terminalTheme(
      PosseColors.light,
      colors: TermColors(
        foreground: const Color(0xFF1F1E1D),
        background: const Color(0xFFFAF8F5),
        palette: palette,
        cursor: const Color(0xFFFFB642),
      ),
    );
    expect(lightLowContrast.cursor.color?.fixedColor, const Color(0xFFFFB642));
    expect(lightLowContrast.cursor.text?.fixedColor, Colors.black);
  });
}
