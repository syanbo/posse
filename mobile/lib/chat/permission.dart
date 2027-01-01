import 'prompt.dart';

/// 手机上还没决定的 PermissionRequest。
///
/// 对话流上的 permission 帧可能比标签轮询更早到。标签若还停在挂起之前
/// （不是 waiting，提示也是空的），不能把这张卡片清掉。见过 waiting 之后
/// 再离开，才算这一轮结束。
class LivePermission {
  const LivePermission({
    this.requestId,
    this.tool = '',
    this.input,
    this.fullCommand = '',
    this.workspace = '',
    this.blockedSegments = const [],
    this.ruleLabel = '',
    this.allowRoundEligible = false,
    this.sawWaiting = false,
    this.settled = false,
  });

  final String? requestId;
  final String tool;
  final Object? input;
  final String fullCommand;
  final String workspace;
  final List<String> blockedSegments;
  final String ruleLabel;
  final bool allowRoundEligible;
  final bool sawWaiting;
  final bool settled;

  LivePermission receive({
    required String requestId,
    required String tool,
    required Object? input,
    required bool alreadyWaiting,
    String fullCommand = '',
    String workspace = '',
    List<String> blockedSegments = const [],
    String ruleLabel = '',
    bool allowRoundEligible = false,
  }) {
    return LivePermission(
      requestId: requestId,
      tool: tool,
      input: input,
      fullCommand: fullCommand,
      workspace: workspace,
      blockedSegments: blockedSegments,
      ruleLabel: ruleLabel,
      allowRoundEligible: allowRoundEligible,
      sawWaiting: sawWaiting || alreadyWaiting,
    );
  }

  LivePermission observe({required bool waiting}) {
    if (waiting) {
      return LivePermission(
        requestId: requestId,
        tool: tool,
        input: input,
        fullCommand: fullCommand,
        workspace: workspace,
        blockedSegments: blockedSegments,
        ruleLabel: ruleLabel,
        allowRoundEligible: allowRoundEligible,
        sawWaiting: true,
        settled: settled,
      );
    }
    if (sawWaiting) return const LivePermission();
    return this;
  }

  LivePermission settle() {
    return LivePermission(sawWaiting: sawWaiting, settled: true);
  }
}

/// 和桌面审批摘要同一组字段，截到 200 个字符，不加省略号。
String permissionSummary(Object? input) {
  if (input is! Map) return '';
  for (final key in ['command', 'file_path', 'path', 'url', 'pattern']) {
    final value = input[key];
    if (value is! String || value.isEmpty) continue;
    final runes = value.runes.toList();
    if (runes.length <= 200) return value;
    return String.fromCharCodes(runes.take(200));
  }
  return '';
}

/// 权限输入里的完整命令（不截断，用于审批卡折叠命令框展开查看）。
String permissionFullCommand(Object? input) {
  if (input is! Map) return '';
  for (final key in ['command', 'file_path', 'path', 'url', 'pattern']) {
    final value = input[key];
    if (value is String && value.isNotEmpty) return value;
  }
  return '';
}

String? permissionBehavior(String key) => switch (key) {
  allowKey => 'allow',
  denyKey => 'deny',
  'allow' => 'allow',
  'allow_round' => 'allow_round',
  'allow_session' => 'allow_session',
  'deny' => 'deny',
  _ => null,
};
