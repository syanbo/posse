// 手机端 Agent 模型、思考深度与快速模式的数据结构、Cursor 变体解析和持久化偏好。
// 语义与桌面 Go 端 internal/agent/models.go 保持一致。

/// 聚合模型（如 Cursor）下某一具体可下发变体。
class AgentModelVariant {
  const AgentModelVariant({
    required this.id,
    this.effort = '',
    this.fast = false,
  });

  final String id;
  final String effort;
  final bool fast;

  factory AgentModelVariant.fromJson(Map<String, Object?> json) =>
      AgentModelVariant(
        id: (json['id'] as String? ?? '').trim(),
        effort: (json['effort'] as String? ?? '').trim().toLowerCase(),
        fast: json['fast'] == true,
      );
}

/// 单个可选模型或 Cursor 聚合模型组。
class AgentModelOption {
  const AgentModelOption({
    required this.id,
    required this.label,
    this.aliases = const [],
    this.description = '',
    this.isDefault = false,
    this.efforts = const [],
    this.defaultEffort = '',
    this.supportsFast = false,
    this.fastUnknown = false,
    this.variants = const [],
  });

  final String id;
  final String label;
  final List<String> aliases;
  final String description;
  final bool isDefault;
  final List<String> efforts;
  final String defaultEffort;
  final bool supportsFast;
  final bool fastUnknown;
  final List<AgentModelVariant> variants;

  factory AgentModelOption.fromJson(Map<String, Object?> json) {
    final id = (json['id'] as String? ?? '').trim();
    final rawLabel = (json['label'] as String? ?? '').trim();
    return AgentModelOption(
      id: id,
      label: rawLabel.isNotEmpty ? rawLabel : id,
      aliases: _stringList(json['aliases']),
      description: (json['description'] as String? ?? '').trim(),
      isDefault: json['default'] == true,
      efforts: _stringList(json['efforts'], lower: true),
      defaultEffort: (json['defaultEffort'] as String? ?? '')
          .trim()
          .toLowerCase(),
      supportsFast: json['supportsFast'] == true,
      fastUnknown: json['fastUnknown'] == true,
      variants: [
        if (json['variants'] case final List raw)
          for (final item in raw)
            if (item is Map)
              AgentModelVariant.fromJson(Map<String, Object?>.from(item)),
      ],
    );
  }
}

/// 服务端 `agent.models` 返回的某家 agent 的完整模型目录。
class AgentModelList {
  const AgentModelList({
    required this.agent,
    this.models = const [],
    this.groups = const [],
    this.efforts = const [],
    this.defaultModel = '',
    this.defaultEffort = '',
    this.defaultFast = false,
    this.supportsFast = false,
    this.source = '',
    this.error = '',
  });

  final String agent;
  final List<AgentModelOption> models;
  final List<AgentModelOption> groups;
  final List<String> efforts;
  final String defaultModel;
  final String defaultEffort;
  final bool defaultFast;
  final bool supportsFast;
  final String source;
  final String error;

  factory AgentModelList.fromJson(Map<String, Object?> json) => AgentModelList(
    agent: normalizeAgentName(json['agent'] as String? ?? ''),
    models: _optionList(json['models']),
    groups: _optionList(json['groups']),
    efforts: _stringList(json['efforts'], lower: true),
    defaultModel: (json['defaultModel'] as String? ?? '').trim(),
    defaultEffort: (json['defaultEffort'] as String? ?? '')
        .trim()
        .toLowerCase(),
    defaultFast: json['defaultFast'] == true,
    supportsFast: json['supportsFast'] == true,
    source: (json['source'] as String? ?? '').trim(),
    error: (json['error'] as String? ?? '').trim(),
  );
}

/// 按 agent 持久化的启动模型、思考深度与快速模式偏好。
class AgentLaunchPref {
  const AgentLaunchPref({
    this.model = '',
    this.modelGroup = '',
    this.modelLabel = '',
    this.effort = '',
    this.fast,
    this.hostId = '',
  });

  final String model;

  /// Cursor 聚合组 ID（从模型列表或默认组选择时记录，供跨机按组重新匹配真实变体；手输未知自定义 ID 时留空）。
  final String modelGroup;
  final String modelLabel;
  final String effort;
  final bool? fast;

  /// 记录该偏好最后一次是在哪台电脑上保存的，用于区分「同机冷启动」与「刚切到另一台电脑但目录未返回」。
  final String hostId;

  bool get isEmpty =>
      model.trim().isEmpty &&
      modelGroup.trim().isEmpty &&
      effort.trim().isEmpty &&
      fast == null;

  AgentLaunchPref copyWith({
    String? model,
    String? modelGroup,
    String? modelLabel,
    String? effort,
    Object? fast = _sentinel,
    String? hostId,
  }) => AgentLaunchPref(
    model: model ?? this.model,
    modelGroup: modelGroup ?? this.modelGroup,
    modelLabel: modelLabel ?? this.modelLabel,
    effort: effort ?? this.effort,
    fast: identical(fast, _sentinel) ? this.fast : fast as bool?,
    hostId: hostId ?? this.hostId,
  );

  Map<String, Object?> toJson() => {
    if (model.trim().isNotEmpty) 'model': model.trim(),
    if (modelGroup.trim().isNotEmpty) 'modelGroup': modelGroup.trim(),
    if (modelLabel.trim().isNotEmpty) 'modelLabel': modelLabel.trim(),
    if (effort.trim().isNotEmpty) 'effort': effort.trim().toLowerCase(),
    if (fast != null) 'fast': fast,
    if (hostId.trim().isNotEmpty) 'hostId': hostId.trim(),
  };

  factory AgentLaunchPref.fromJson(Map<String, Object?> json) =>
      AgentLaunchPref(
        model: (json['model'] as String? ?? '').trim(),
        modelGroup: (json['modelGroup'] as String? ?? '').trim(),
        modelLabel: (json['modelLabel'] as String? ?? '').trim(),
        effort: (json['effort'] as String? ?? '').trim().toLowerCase(),
        fast: json['fast'] is bool ? json['fast'] as bool : null,
        hostId: (json['hostId'] as String? ?? '').trim(),
      );

  @override
  bool operator ==(Object other) =>
      other is AgentLaunchPref &&
      other.model == model &&
      other.modelGroup == modelGroup &&
      other.modelLabel == modelLabel &&
      other.effort == effort &&
      other.fast == fast &&
      other.hostId == hostId;

  @override
  int get hashCode =>
      Object.hash(model, modelGroup, modelLabel, effort, fast, hostId);
}

const _sentinel = Object();

String normalizeAgentName(String? agent) {
  final n = (agent ?? '').trim().toLowerCase();
  if (n == 'claude-code' || n == 'claudecode') return 'claude';
  if (n == 'cursor-agent' || n == 'cursoragent') return 'cursor';
  if (n == 'agy') return 'antigravity';
  return n;
}

/// 本版手机端支持的 agent 集合（兼容连接旧版电脑时过滤已下线或不支持的项）。
const supportedAgents = {'claude', 'codex', 'grok', 'cursor', 'antigravity'};

bool isSupportedAgent(String? agent) =>
    supportedAgents.contains(normalizeAgentName(agent));

/// 报告某家 agent 是否支持启动前配置模型、思考深度与快速模式。
bool canConfigureAgentModel(String? agent) => isSupportedAgent(agent);

/// 返回某家 agent 的静态默认思考深度顺序（与 Go 端 DefaultEfforts 对齐）。
List<String> defaultEffortsFor(String agent) {
  switch (normalizeAgentName(agent)) {
    case 'claude':
      return const ['low', 'medium', 'high', 'xhigh', 'max'];
    case 'codex':
      return const ['minimal', 'low', 'medium', 'high', 'xhigh'];
    case 'grok':
    case 'antigravity':
      return const ['low', 'medium', 'high'];
    default:
      return const [];
  }
}

/// 返回界面展示的模型列表：有聚合分组（Cursor）时优先用 groups，否则用 models。
List<AgentModelOption> displayModels(AgentModelList list) =>
    list.groups.isNotEmpty ? list.groups : list.models;

/// 报告模型选项是否按 ID 或任意短别名匹配指定字符串（忽略大小写）。
bool optionMatchesId(AgentModelOption opt, String id) {
  final needle = id.trim().toLowerCase();
  if (needle.isEmpty) return false;
  if (opt.id.toLowerCase() == needle) return true;
  for (final alias in opt.aliases) {
    if (alias.toLowerCase() == needle) return true;
  }
  return false;
}

/// 按组 ID、别名或精确平铺变体 ID 查找对应的展示模型（不做字面后缀改写，避免误伤手输自定义 ID）。
AgentModelOption? findDisplayModel(AgentModelList list, String id) {
  final needle = id.trim().toLowerCase();
  if (needle.isEmpty) return null;
  final models = displayModels(list);
  for (final opt in models) {
    if (optionMatchesId(opt, needle)) return opt;
  }
  for (final opt in models) {
    for (final v in opt.variants) {
      if (v.id.toLowerCase() == needle) return opt;
    }
  }
  return null;
}

/// 查找与指定精确变体 ID 匹配的变体条目（用于 Cursor 平铺变体反推真实档位与快速态）。
AgentModelVariant? findModelVariant(AgentModelOption? opt, String id) {
  if (opt == null || opt.variants.isEmpty) return null;
  final needle = id.trim().toLowerCase();
  if (needle.isEmpty) return null;
  for (final v in opt.variants) {
    if (v.id.toLowerCase() == needle) return v;
  }
  return null;
}

/// 统一计算某家 agent 在当前目录与偏好下的有效档位列表、有效档位值与快速模式支持态，
/// 确保界面展示与 `session.tabs.createTerminal` 发参遵循同一套约束，不会发出被界面隐藏的陈旧覆写。
({
  AgentModelOption? selectedOption,
  AgentModelOption? capabilityOption,
  AgentModelVariant? matchedVariant,
  List<String> efforts,
  String effectiveEffort,
  bool supportsFast,
  bool defaultFast,
})
effectiveLaunchCapabilities(
  String agentName,
  AgentModelList catalog,
  AgentLaunchPref pref,
) {
  final norm = normalizeAgentName(agentName);
  final selId = pref.model.trim();
  final groupId = pref.modelGroup.trim();
  // 先精确匹配 model，未命中时再按已记录的 Cursor modelGroup 匹配目标主机上的同组模型（手输自定义 ID 时 groupId 为空）。
  var selOpt = selId.isNotEmpty ? findDisplayModel(catalog, selId) : null;
  if (selOpt == null && groupId.isNotEmpty) {
    selOpt = findDisplayModel(catalog, groupId);
  }
  final defOpt =
      selId.isEmpty && groupId.isEmpty && catalog.defaultModel.isNotEmpty
      ? findDisplayModel(catalog, catalog.defaultModel)
      : null;
  final capOpt = selOpt ?? defOpt;
  final matchedVariant = norm == 'cursor'
      ? findModelVariant(selOpt, selId)
      : null;

  List<String> efforts;
  final catalogLoaded =
      displayModels(catalog).isNotEmpty || catalog.efforts.isNotEmpty;
  if (capOpt != null) {
    efforts = capOpt.efforts;
  } else if (!catalogLoaded) {
    // 目录尚未返回时不拿静态默认档位替代目标主机能力，防止对无档位模型（如 Haiku）提前展示或发送 effort。
    efforts = const [];
  } else if (selId.isEmpty || norm != 'cursor') {
    efforts = catalog.efforts.isNotEmpty
        ? catalog.efforts
        : defaultEffortsFor(norm);
  } else {
    efforts = const [];
  }

  final rawEffort = pref.effort.trim().toLowerCase();
  // 仅当平铺变体对应的是非默认档位时（如手输/历史保存的 gpt-5.4-low）才反推其档位；
  // 组默认变体（如选择 Default 后落盘的 gpt-5.4-high）保持 effectiveEffort 为空，让界面正确高亮「默认」。
  final inferredVariantEffort =
      matchedVariant != null &&
          matchedVariant.effort.isNotEmpty &&
          matchedVariant.effort != (selOpt?.defaultEffort ?? '')
      ? matchedVariant.effort
      : '';
  final effectiveEffort = rawEffort.isNotEmpty
      ? rawEffort
      : inferredVariantEffort;
  final supportsFast = optionSupportsFast(catalog, capOpt, effectiveEffort);
  final defaultFast = norm == 'cursor'
      ? (matchedVariant?.fast ?? false)
      : catalog.defaultFast;

  return (
    selectedOption: selOpt,
    capabilityOption: capOpt,
    matchedVariant: matchedVariant,
    efforts: efforts,
    effectiveEffort: effectiveEffort,
    supportsFast: supportsFast,
    defaultFast: defaultFast,
  );
}

/// 报告指定模型与档位是否支持快速模式（对 Cursor 变体组按 `(effectiveEffort, fast: true)` 精确检查）。
bool optionSupportsFast(
  AgentModelList list,
  AgentModelOption? opt,
  String effort,
) {
  if (opt == null) return list.supportsFast;
  if (opt.variants.isNotEmpty) {
    var eff = effort.trim().toLowerCase();
    if (eff.isEmpty) eff = opt.defaultEffort;
    for (final v in opt.variants) {
      if (v.effort == eff && v.fast) return true;
    }
    return false;
  }
  return opt.supportsFast;
}

/// 将界面选择解析为实际传给 `session.tabs.createTerminal` 的 `(model, effort, fast)`。
/// 对 Cursor：反查真实变体 ID（不拼不存在的合成组 ID），若未拉到目录或直传平铺变体则原样保留。
({String model, String effort, bool? fast}) resolveLaunchModel(
  String agentName,
  AgentModelList list,
  String selId,
  String effort,
  bool? fast, {
  String modelGroup = '',
}) {
  final name = normalizeAgentName(agentName);
  final id = selId.trim();
  final groupId = modelGroup.trim();
  var eff = effort.trim().toLowerCase();
  var wantFast = fast;
  if (name == 'cursor') {
    var lookupId = id;
    if (lookupId.isEmpty) {
      if (eff.isEmpty && wantFast == null) {
        return (model: '', effort: '', fast: null);
      }
      // 主机默认 Cursor 模型组支持档位/快速覆写时，按 defaultModel 组反查真实变体 ID。
      lookupId = list.defaultModel.trim();
      if (lookupId.isEmpty) {
        return (model: '', effort: '', fast: null);
      }
    }
    final models = displayModels(list);
    AgentModelOption? opt;
    AgentModelVariant? exactVariant;
    for (final m in models) {
      if (optionMatchesId(m, lookupId)) {
        opt = m;
        break;
      }
    }
    if (opt == null) {
      for (final m in models) {
        for (final v in m.variants) {
          if (v.id.toLowerCase() == lookupId.toLowerCase()) {
            // 未覆写档位与快速态时直接保留真实平铺变体 ID
            if (eff.isEmpty && wantFast == null) {
              return (model: v.id, effort: '', fast: null);
            }
            opt = m;
            exactVariant = v;
            if (eff.isEmpty) eff = v.effort;
            wantFast ??= v.fast;
            break;
          }
        }
        if (opt != null) break;
      }
    }
    // 若精确变体未在目标目录命中，且调用方传入的是已记录的 groupId（跨机同组适配），
    // 按该组在目标主机上的实际变体集合与已验证的 (eff, wantFast) 重新匹配，不再依赖字面 -fast 剥离。
    if (opt == null && models.isNotEmpty && groupId.isNotEmpty) {
      opt = findDisplayModel(list, groupId);
    }
    if (opt == null || opt.variants.isEmpty) {
      // 目标电脑目录已加载且明确不含已记住的 Cursor 模型组时，回退到目标默认模型，绝不发出不存在的旧变体 ID。
      if (opt == null && models.isNotEmpty && groupId.isNotEmpty) {
        return (model: '', effort: '', fast: null);
      }
      return (model: id, effort: '', fast: null);
    }
    // 若传入的档位不在当前模型组支持的变体集合里（如跨机残留的陈旧档位），忽略该档位回退到组默认档位。
    if (eff.isNotEmpty && !opt.variants.any((v) => v.effort == eff)) {
      eff = '';
      if (id.isEmpty && wantFast == null) {
        return (model: '', effort: '', fast: null);
      }
    }
    final targetEff = eff.isNotEmpty ? eff : opt.defaultEffort;
    final preferFast = wantFast == true;
    // 若调用方已显式给出满足目标档位与快速态的精确变体 ID（如 gpt-5.4-extra-high），原样保留不改写为同档位另一变体。
    if (exactVariant != null &&
        exactVariant.effort == targetEff &&
        exactVariant.fast == preferFast) {
      return (model: exactVariant.id, effort: '', fast: null);
    }
    if (preferFast) {
      for (final v in opt.variants) {
        if (v.effort == targetEff && v.fast) {
          return (model: v.id, effort: '', fast: null);
        }
      }
    }
    for (final v in opt.variants) {
      if (v.effort == targetEff && !v.fast) {
        return (model: v.id, effort: '', fast: null);
      }
    }
    for (final v in opt.variants) {
      if (v.effort == targetEff) {
        return (model: v.id, effort: '', fast: null);
      }
    }
    return (model: opt.variants.first.id, effort: '', fast: null);
  }
  return (model: id, effort: eff, fast: wantFast);
}

List<String> _stringList(Object? raw, {bool lower = false}) {
  if (raw is! List) return const [];
  final out = <String>[];
  for (final item in raw) {
    if (item is String) {
      final s = lower ? item.trim().toLowerCase() : item.trim();
      if (s.isNotEmpty) out.add(s);
    }
  }
  return out;
}

List<AgentModelOption> _optionList(Object? raw) {
  if (raw is! List) return const [];
  final out = <AgentModelOption>[];
  for (final item in raw) {
    if (item is Map) {
      out.add(AgentModelOption.fromJson(Map<String, Object?>.from(item)));
    }
  }
  return out;
}
