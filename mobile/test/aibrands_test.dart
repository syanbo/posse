import 'dart:io';

import 'package:flutter/material.dart';
import 'package:flutter_svg/flutter_svg.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/ui/aibrands.dart';
import 'package:posse_mobile/ui/brand_paths.dart';
import 'package:posse_mobile/ui/svg_path.dart';
import 'package:posse_mobile/ui/theme.dart';
import 'package:posse_mobile/ui/widgets.dart';

void main() {
  test('全部 16 枚品牌 SVG 资产存在且与 Go 端保持一致', () {
    expect(AiBrands.all.length, 16);
    final seen = <String>{};
    var colorCount = 0;
    for (final b in AiBrands.all) {
      expect(seen.add(b.slug), isTrue, reason: 'duplicate slug ${b.slug}');
      expect(AiBrands.lookup(b.slug), same(b));

      void checkFile(bool color) {
        final path = b.assetPath(color: color);
        final file = File(path);
        expect(file.existsSync(), isTrue, reason: 'missing $path');
        final raw = file.readAsStringSync();
        expect(raw.startsWith('<svg'), isTrue, reason: 'invalid svg $path');
        for (final bad in const [
          '<filter',
          '<mask',
          '<style',
          '1em',
          'flex:none',
        ]) {
          expect(raw.contains(bad), isFalse, reason: '$path contains $bad');
        }
        final goFile = File(
          '../internal/aibrands/assets/${b.slug}${color && b.hasColor ? '-color' : ''}.svg',
        );
        expect(goFile.existsSync(), isTrue, reason: 'missing Go asset ${goFile.path}');
        expect(
          raw,
          goFile.readAsStringSync(),
          reason: '$path drifted from Go asset',
        );
      }

      checkFile(false);
      if (b.hasColor) {
        colorCount++;
        checkFile(true);
      } else {
        expect(b.assetPath(color: true), b.assetPath(color: false));
      }
    }
    expect(colorCount, 9);
    expect(File('assets/aibrands/LICENSE').existsSync(), isTrue);
  });

  test('matchModel 与 Go 端共享测试向量完全一致', () {
    const cases = <(String, String, String, String?)>[
      ('claude', 'claude-opus-4-6', 'Opus 4.6', 'claude'),
      ('claude', 'opus', 'Opus', 'claude'),
      ('claude', 'sonnet', 'Sonnet 4.6', 'claude'),
      ('claude', 'haiku', 'Haiku', 'claude'),
      ('codex', 'gpt-5.4', 'GPT-5.4', 'openai'),
      ('codex', 'gpt-5.3-codex', 'GPT-5.3 Codex', 'codex'),
      ('codex', 'o3', 'o3', 'openai'),
      ('codex', 'o4-mini', 'o4-mini', 'openai'),
      ('antigravity', 'gemini-4-neon', 'Gemini 4 Neon', 'gemini'),
      ('antigravity', 'gemini-pro-orchestrator-neon', 'Orchestrator (Neon)', 'gemini'),
      ('grok', 'grok-4', 'Grok 4', 'grok'),
      ('grok', 'gpt-5.4', 'GPT-5.4', 'openai'),
      ('opencode', 'google-ai-plan/gemini-4-neon', 'Gemini 4 Neon', 'gemini'),
      ('opencode', 'google-ai-plan/custom-preview', 'Custom Preview', 'google'),
      ('opencode', 'anthropic/claude-sonnet-4-6', 'Claude Sonnet 4.6', 'claude'),
      ('opencode', 'anthropic/custom-model', 'Custom', 'anthropic'),
      ('opencode', 'opencode/deepseek-v4.1-flash-free', 'DeepSeek V4.1 Flash', 'deepseek'),
      ('opencode', 'opencode/big-pickle', 'Big Pickle', 'opencode'),
      ('opencode', 'openrouter/qwen/qwen3-coder', 'Qwen3 Coder', 'qwen'),
      ('opencode', 'openrouter/auto', 'Auto', 'openrouter'),
      ('opencode', 'ollama/llama4-scout', 'Llama 4 Scout', 'ollama'),
      ('opencode', 'moonshot/kimi-k2', 'Kimi K2', 'kimi'),
      ('opencode', 'volcengine/doubao-seed-code', 'Doubao Seed', 'doubao'),
      ('opencode', 'openai/gpt-5.4', 'GPT-5.4', 'openai'),
      ('', 'gpt4o', 'GPT4o', 'openai'),
      ('', 'deepseekv3', 'DeepSeekV3', 'deepseek'),
      ('', 'claude4', 'Claude4', 'claude'),
      ('', 'grok4', 'Grok4', 'grok'),
      ('', 'kimi2', 'Kimi2', 'kimi'),
      ('', 'gptfoo', 'GptFoo', null),
      ('', 'kimia', 'Kimia', null),
      ('', 'pro1-custom', 'Pro1 Custom', null),
      ('', 'my-private-model', 'My Model', null),
      ('', '', '', null),
    ];
    for (final (agent, id, label, want) in cases) {
      final got = AiBrands.matchModel(agent, id, label);
      expect(
        got?.slug,
        want,
        reason: 'matchModel($agent, $id, $label)',
      );
    }
  });

  testWidgets('AiBrandIcon 在浅色与深色主题下均可正常渲染并透传 currentColor', (tester) async {
    for (final brightness in Brightness.values) {
      final theme = posseTheme(brightness);
      final expectedFg = theme.extension<PosseColors>()!.text;
      await tester.pumpWidget(
        MaterialApp(
          theme: theme,
          themeAnimationDuration: Duration.zero,
          home: Scaffold(
            body: Row(
              children: [
                for (final b in AiBrands.all) AiBrandIcon(b, size: Ic.small),
              ],
            ),
          ),
        ),
      );
      expect(find.byType(AiBrandIcon), findsNWidgets(16));
      final kimiSvg = tester.widget<SvgPicture>(
        find.descendant(
          of: find.byWidgetPredicate(
            (w) => w is AiBrandIcon && w.brand.slug == 'kimi',
          ),
          matching: find.byType(SvgPicture),
        ),
      );
      final loader = kimiSvg.bytesLoader as SvgAssetLoader;
      expect(loader.theme?.currentColor, expectedFg);
    }
  });

  testWidgets('主 Agent 品牌路径（含新 Codex / OpenCode）解析并渲染正常', (tester) async {
    for (final d in const [
      brandClaudePath,
      brandCodexPath,
      brandGrokPath,
      brandAntigravityPath,
      brandOpenCodePath,
    ]) {
      final bounds = parseSvgPath(d).getBounds();
      expect(bounds.width, greaterThan(0));
      expect(bounds.height, greaterThan(0));
    }
    for (final brightness in Brightness.values) {
      await tester.pumpWidget(
        MaterialApp(
          theme: posseTheme(brightness),
          home: const Scaffold(
            body: Row(
              children: [
                AgentTile(agent: 'claude'),
                AgentTile(agent: 'codex'),
                AgentTile(agent: 'grok'),
                AgentTile(agent: 'antigravity'),
                AgentTile(agent: 'opencode'),
              ],
            ),
          ),
        ),
      );
      expect(find.byType(AgentTile), findsNWidgets(5));
    }
  });
}
