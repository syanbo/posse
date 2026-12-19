import 'package:flutter/material.dart';
import 'package:flutter_svg/flutter_svg.dart';

import 'theme.dart';

/// 精简的 16 枚 P0 高频 AI 厂商标（源自 @lobehub/icons-static-svg v1.107.0，MIT），
/// 资产与匹配规则与 Go 端 internal/aibrands 保持严格一致。
class AiBrand {
  const AiBrand({
    required this.slug,
    required this.name,
    required this.hasColor,
  });

  final String slug;
  final String name;
  final bool hasColor;

  String assetPath({bool color = true}) =>
      'assets/aibrands/$slug${color && hasColor ? '-color' : ''}.svg';
}

abstract final class AiBrands {
  static const all = <AiBrand>[
    AiBrand(slug: 'claude', name: 'Claude', hasColor: true),
    AiBrand(slug: 'openai', name: 'OpenAI', hasColor: false),
    AiBrand(slug: 'codex', name: 'Codex', hasColor: true),
    AiBrand(slug: 'grok', name: 'Grok', hasColor: false),
    AiBrand(slug: 'antigravity', name: 'Antigravity', hasColor: false),
    AiBrand(slug: 'gemini', name: 'Gemini', hasColor: true),
    AiBrand(slug: 'opencode', name: 'OpenCode', hasColor: false),
    AiBrand(slug: 'anthropic', name: 'Anthropic', hasColor: false),
    AiBrand(slug: 'google', name: 'Google', hasColor: true),
    AiBrand(slug: 'deepseek', name: 'DeepSeek', hasColor: true),
    AiBrand(slug: 'qwen', name: 'Qwen', hasColor: true),
    AiBrand(slug: 'kimi', name: 'Kimi', hasColor: true),
    AiBrand(slug: 'doubao', name: 'Doubao', hasColor: true),
    AiBrand(slug: 'openrouter', name: 'OpenRouter', hasColor: true),
    AiBrand(slug: 'ollama', name: 'Ollama', hasColor: false),
    AiBrand(slug: 'mcp', name: 'MCP', hasColor: false),
  ];

  static final Map<String, AiBrand> _bySlug = {
    for (final b in all) b.slug: b,
  };

  static AiBrand? lookup(String slug) => _bySlug[slug.trim().toLowerCase()];

  /// 根据 agent 名称、模型 ID（可含 provider/model 前缀）与展示名推断 AI 厂商标；
  /// 规则与 Go 端 internal/aibrands.MatchModel 保持一致。
  static AiBrand? matchModel(
    String agentName,
    String modelId, [
    String modelLabel = '',
  ]) {
    final id = modelId.trim().toLowerCase();
    final label = modelLabel.trim().toLowerCase();
    if (id.isEmpty && label.isEmpty) return null;

    final slash = id.indexOf('/');
    final hasSlash = slash >= 0;
    final provider = hasSlash ? id.substring(0, slash) : '';
    final rest = hasSlash ? id.substring(slash + 1) : '';
    final modelPart = hasSlash && rest.isNotEmpty ? rest : id;

    final byModel = _matchModelTokens(_splitTokens('$modelPart $label'));
    if (byModel != null) return lookup(byModel);

    if (hasSlash) {
      final byProvider = _matchProvider(provider);
      if (byProvider != null) return lookup(byProvider);
    }

    if (agentName.trim().toLowerCase() == 'claude' &&
        _hasClaudeTierToken(_splitTokens('$modelPart $label'))) {
      return lookup('claude');
    }

    return null;
  }

  static final _sepRe = RegExp(r'[^a-z0-9]+');

  static List<String> _splitTokens(String s) =>
      s.split(_sepRe).where((t) => t.isNotEmpty).toList(growable: false);

  static String? _matchModelTokens(List<String> tokens) {
    for (final tk in tokens) {
      if (tk == 'codex' || tk.startsWith('codex')) return 'codex';
    }
    for (final tk in tokens) {
      if (tk == 'claude' || tk.startsWith('claude')) return 'claude';
      if (tk == 'gemini' || tk.startsWith('gemini')) return 'gemini';
      if (tk == 'gpt' ||
          _isPrefixedVersion(tk, 'gpt') ||
          tk == 'chatgpt' ||
          tk == 'openai' ||
          tk == 'o1' ||
          tk == 'o3' ||
          tk == 'o4') {
        return 'openai';
      }
      if (tk == 'grok' || _isPrefixedVersion(tk, 'grok') || tk == 'xai') {
        return 'grok';
      }
      if (tk == 'deepseek' || tk.startsWith('deepseek')) return 'deepseek';
      if (tk == 'qwen' ||
          tk.startsWith('qwen') ||
          tk == 'qwq' ||
          tk == 'tongyi') {
        return 'qwen';
      }
      if (tk == 'kimi' || _isPrefixedVersion(tk, 'kimi') || tk == 'moonshot') {
        return 'kimi';
      }
      if (tk == 'doubao' || tk.startsWith('doubao') || tk == 'bytedance') {
        return 'doubao';
      }
      if (tk == 'antigravity') return 'antigravity';
    }
    return null;
  }

  static bool _isPrefixedVersion(String tk, String prefix) {
    if (!tk.startsWith(prefix) || tk.length <= prefix.length) return false;
    final code = tk.codeUnitAt(prefix.length);
    return code >= 0x30 && code <= 0x39;
  }

  static String? _matchProvider(String provider) {
    switch (provider) {
      case 'anthropic':
        return 'anthropic';
      case 'claude':
        return 'claude';
      case 'openai':
        return 'openai';
      case 'codex':
        return 'codex';
      case 'google' || 'google-ai-plan' || 'google-vertex' || 'vertex':
        return 'google';
      case 'gemini':
        return 'gemini';
      case 'xai' || 'grok':
        return 'grok';
      case 'deepseek':
        return 'deepseek';
      case 'qwen' || 'dashscope' || 'bailian' || 'alibaba' || 'alibabacloud':
        return 'qwen';
      case 'kimi' || 'moonshot' || 'moonshotai':
        return 'kimi';
      case 'doubao' || 'volcengine' || 'ark':
        return 'doubao';
      case 'openrouter':
        return 'openrouter';
      case 'ollama':
        return 'ollama';
      case 'opencode':
        return 'opencode';
      case 'antigravity':
        return 'antigravity';
    }
    final dash = provider.indexOf('-');
    if (dash > 0) {
      switch (provider.substring(0, dash)) {
        case 'google':
          return 'google';
        case 'anthropic':
          return 'anthropic';
        case 'openai':
          return 'openai';
        case 'deepseek':
          return 'deepseek';
        case 'qwen':
          return 'qwen';
        case 'moonshot' || 'kimi':
          return 'kimi';
        case 'doubao':
          return 'doubao';
        case 'openrouter':
          return 'openrouter';
        case 'ollama':
          return 'ollama';
      }
    }
    return null;
  }

  static bool _hasClaudeTierToken(List<String> tokens) {
    for (final tk in tokens) {
      if (tk == 'opus' || tk == 'sonnet' || tk == 'haiku') return true;
    }
    return false;
  }
}

/// 绘制 AI 厂商标：有官方彩色变体时按原色绘制，纯单色品牌随主题文字色自适应。
class AiBrandIcon extends StatelessWidget {
  const AiBrandIcon(
    this.brand, {
    super.key,
    this.size = Ic.small,
    this.monoColor,
    this.preferColor = true,
  });

  final AiBrand brand;
  final double size;
  final Color? monoColor;
  final bool preferColor;

  @override
  Widget build(BuildContext context) {
    final useColor = preferColor && brand.hasColor;
    final fg = monoColor ?? PosseColors.of(context).text;
    return SvgPicture.asset(
      brand.assetPath(color: useColor),
      width: size,
      height: size,
      // 始终传入 SvgTheme.currentColor：像 kimi-color.svg 这类“彩点 + currentColor 主体”
      // 的混合彩标在深色模式下也能正确变白，避免默认落回纯黑。
      theme: SvgTheme(currentColor: fg),
      colorFilter: useColor ? null : ColorFilter.mode(fg, BlendMode.srcIn),
      semanticsLabel: brand.name,
    );
  }
}
