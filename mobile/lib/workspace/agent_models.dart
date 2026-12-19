// 手机端 Agent 模型、思考深度与快速模式的数据结构、参数解析和持久化偏好。
// 语义与桌面 Go 端 internal/agent/models.go 保持一致。

/// 单个可选模型。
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
    );
  }
}

/// 服务端 `agent.models` 返回的某家 agent 的完整模型目录。
class AgentModelList {
  const AgentModelList({
    required this.agent,
    this.models = const [],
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
    this.modelLabel = '',
    this.effort = '',
    this.fast,
    this.hostId = '',
  });

  final String model;
  final String modelLabel;
  final String effort;
  final bool? fast;

  /// 记录该偏好最后一次是在哪台电脑上保存的，用于区分「同机冷启动」与「刚切到另一台电脑但目录未返回」。
  final String hostId;

  bool get isEmpty =>
      model.trim().isEmpty && effort.trim().isEmpty && fast == null;

  AgentLaunchPref copyWith({
    String? model,
    String? modelLabel,
    String? effort,
    Object? fast = _sentinel,
    String? hostId,
  }) => AgentLaunchPref(
    model: model ?? this.model,
    modelLabel: modelLabel ?? this.modelLabel,
    effort: effort ?? this.effort,
    fast: identical(fast, _sentinel) ? this.fast : fast as bool?,
    hostId: hostId ?? this.hostId,
  );

  Map<String, Object?> toJson() => {
    if (model.trim().isNotEmpty) 'model': model.trim(),
    if (modelLabel.trim().isNotEmpty) 'modelLabel': modelLabel.trim(),
    if (effort.trim().isNotEmpty) 'effort': effort.trim().toLowerCase(),
    if (fast != null) 'fast': fast,
    if (hostId.trim().isNotEmpty) 'hostId': hostId.trim(),
  };

  factory AgentLaunchPref.fromJson(Map<String, Object?> json) =>
      AgentLaunchPref(
        model: (json['model'] as String? ?? '').trim(),
        modelLabel: (json['modelLabel'] as String? ?? '').trim(),
        effort: (json['effort'] as String? ?? '').trim().toLowerCase(),
        fast: json['fast'] is bool ? json['fast'] as bool : null,
        hostId: (json['hostId'] as String? ?? '').trim(),
      );

  @override
  bool operator ==(Object other) =>
      other is AgentLaunchPref &&
      other.model == model &&
      other.modelLabel == modelLabel &&
      other.effort == effort &&
      other.fast == fast &&
      other.hostId == hostId;

  @override
  int get hashCode => Object.hash(model, modelLabel, effort, fast, hostId);
}

const _sentinel = Object();

String normalizeAgentName(String? agent) {
  final n = (agent ?? '').trim().toLowerCase();
  if (n == 'claude-code' || n == 'claudecode') return 'claude';
  if (n == 'cursor' || n == 'cursor-agent' || n == 'cursoragent') return 'grok';
  if (n == 'agy') return 'antigravity';
  return n;
}

/// 本版手机端支持的 agent 集合（兼容连接旧版电脑时过滤已下线或不支持的项）。
const supportedAgents = {'claude', 'codex', 'grok', 'antigravity', 'opencode'};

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
      return const ['low', 'medium', 'high', 'xhigh'];
    case 'antigravity':
      return const ['low', 'medium', 'high'];
    case 'opencode':
      return const ['none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max'];
    default:
      return const [];
  }
}

/// 返回界面展示的模型列表。
List<AgentModelOption> displayModels(AgentModelList list) => list.models;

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

/// 按 ID 或别名查找对应的展示模型（不做字面后缀改写，避免误伤手输自定义 ID）。
AgentModelOption? findDisplayModel(AgentModelList list, String id) {
  final needle = id.trim().toLowerCase();
  if (needle.isEmpty) return null;
  for (final opt in displayModels(list)) {
    if (optionMatchesId(opt, needle)) return opt;
  }
  return null;
}

/// 统一计算某家 agent 在当前目录与偏好下的有效档位列表、有效档位值与快速模式支持态，
/// 确保界面展示与 `session.tabs.createTerminal` 发参遵循同一套约束，不会发出被界面隐藏的陈旧覆写。
({
  AgentModelOption? selectedOption,
  AgentModelOption? capabilityOption,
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
  final selOpt = selId.isNotEmpty ? findDisplayModel(catalog, selId) : null;
  final defOpt = selId.isEmpty && catalog.defaultModel.isNotEmpty
      ? findDisplayModel(catalog, catalog.defaultModel)
      : null;
  final capOpt = selOpt ?? defOpt;

  List<String> efforts;
  final catalogLoaded =
      displayModels(catalog).isNotEmpty || catalog.efforts.isNotEmpty;
  if (capOpt != null) {
    efforts = capOpt.efforts;
  } else if (!catalogLoaded || norm == 'opencode') {
    // 目录尚未返回，或 OpenCode 未确定具体模型时，不拿静态默认档位替代目标主机能力，防止发出无模型依托的变体。
    efforts = const [];
  } else {
    efforts = catalog.efforts.isNotEmpty
        ? catalog.efforts
        : defaultEffortsFor(norm);
  }

  final effectiveEffort = pref.effort.trim().toLowerCase();
  final supportsFast = optionSupportsFast(catalog, capOpt, effectiveEffort);
  final defaultFast = catalog.defaultFast;

  return (
    selectedOption: selOpt,
    capabilityOption: capOpt,
    efforts: efforts,
    effectiveEffort: effectiveEffort,
    supportsFast: supportsFast,
    defaultFast: defaultFast,
  );
}

/// 报告指定模型是否支持快速模式。
bool optionSupportsFast(
  AgentModelList list,
  AgentModelOption? opt, [
  String effort = '',
]) {
  if (opt == null) return list.supportsFast;
  return opt.supportsFast;
}

/// 将界面选择解析为实际传给 `session.tabs.createTerminal` 的 `(model, effort, fast)`。
/// 对 Grok：仅选了快速模式但未显式选模型时，补上目录默认模型以承载 `[fast=true|false]` 参数。
({String model, String effort, bool? fast}) resolveLaunchModel(
  String agentName,
  AgentModelList list,
  String selId,
  String effort,
  bool? fast,
) {
  final name = normalizeAgentName(agentName);
  var id = selId.trim();
  var eff = effort.trim().toLowerCase();
  var wantFast = fast;
  if (name == 'grok' && id.isEmpty && wantFast != null) {
    id = list.defaultModel.trim();
    if (id.isEmpty) {
      wantFast = null;
    }
  }
  if (name == 'opencode' && id.isEmpty && eff.isNotEmpty) {
    id = list.defaultModel.trim();
    if (id.isEmpty) {
      eff = '';
    }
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
