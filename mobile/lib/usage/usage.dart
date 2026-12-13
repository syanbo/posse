import 'dart:async';
import 'dart:convert';
import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:shared_preferences/shared_preferences.dart';
import 'package:url_launcher/url_launcher.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../ui/loading.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import '../ui/reicon.dart';

// 各 agent 的套餐用量（Posse 扩展 posse.usage.v1 的 usage.get）。电脑上的 Posse 只在 agent 运行时
// 顺带更新读数，手机这边定时取一次就够了。

DateTime? _ms(Object? v) {
  final n = (v as num?)?.toInt() ?? 0;
  return n > 0 ? DateTime.fromMillisecondsSinceEpoch(n) : null;
}

/// 一个限额窗口：用了多少、多长、什么时候重置。[name] 是分池（Claude 的 Fable、Grok 的 Auto 和 API），
/// 空的是总额度；[at] 是分池自己的读数时间，和整家的不是同一份读数时才有。
class UsageWindow {
  const UsageWindow({
    required this.percent,
    this.minutes = 0,
    this.resetsAt,
    this.name = '',
    this.quotaId = '',
    this.at,
    this.unknown = false,
  });

  final double percent;
  final int minutes;
  final DateTime? resetsAt;
  final String name;
  final String quotaId;
  final DateTime? at;
  final bool unknown;

  factory UsageWindow.fromJson(Map<String, Object?> j) => UsageWindow(
    percent: (j['percent'] as num?)?.toDouble() ?? 0,
    minutes: (j['minutes'] as num?)?.toInt() ?? 0,
    resetsAt: _ms(j['resetsAt']),
    name: j['name'] as String? ?? '',
    quotaId: j['quotaId'] as String? ?? '',
    at: _ms(j['at']),
    unknown: j['unknown'] == true,
  );
}

/// 金额，单位美分；[limit] 为 0 是没有上限。
class UsageMoney {
  const UsageMoney({required this.used, this.limit = 0, this.at});

  final double used;
  final double limit;
  final DateTime? at;

  static UsageMoney? fromJson(Object? v) {
    if (v is! Map) return null;
    return UsageMoney(
      used: (v['used'] as num?)?.toDouble() ?? 0,
      limit: (v['limit'] as num?)?.toDouble() ?? 0,
      at: _ms(v['at']),
    );
  }
}

class AgentUsage {
  const AgentUsage({
    required this.agent,
    required this.windows,
    required this.updatedAt,
    this.plan = '',
    this.account = '',
    this.spend,
    this.onDemand,
    this.shares = const [],
    this.sharesAt,
    this.resets,
    this.resetsExpireAt,
    this.resetsAt,
    this.aiCredits,
    this.aiCreditsAt,
  });

  final String agent;
  final String plan;
  final String account;
  final List<UsageWindow> windows;
  final DateTime updatedAt;

  /// 套餐内的金额（Grok）
  final UsageMoney? spend;

  /// 超出套餐后按量付费的部分
  final UsageMoney? onDemand;

  /// 本周用量用在了哪（Claude）：名字和百分比
  final List<(String, double)> shares;
  final DateTime? sharesAt;

  /// 重置卡（Codex）：张数、最早一张的过期时间、读数时间
  final int? resets;
  final DateTime? resetsExpireAt;
  final DateTime? resetsAt;

  final int? aiCredits;
  final DateTime? aiCreditsAt;

  factory AgentUsage.fromJson(Map<String, Object?> j) {
    final shares = j['shares'] as Map?;
    final resets = j['resets'] as Map?;
    final credits = j['aiCredits'] as Map?;
    return AgentUsage(
      agent: j['agent'] as String? ?? '',
      plan: planName(j['plan'] as String? ?? ''),
      account: (j['account'] as String? ?? '').trim(),
      windows: [
        for (final w in (j['windows'] as List?) ?? const [])
          UsageWindow.fromJson((w as Map).cast<String, Object?>()),
      ],
      updatedAt: _ms(j['updatedAt']) ?? DateTime.fromMillisecondsSinceEpoch(0),
      spend: UsageMoney.fromJson(j['spend']),
      onDemand: UsageMoney.fromJson(j['onDemand']),
      shares: [
        for (final it in (shares?['items'] as List?) ?? const [])
          (
            (it as Map)['name'] as String? ?? '',
            (it['percent'] as num?)?.toDouble() ?? 0,
          ),
      ],
      sharesAt: _ms(shares?['at']),
      resets: (resets?['count'] as num?)?.toInt(),
      resetsExpireAt: _ms(resets?['expiresAt']),
      resetsAt: _ms(resets?['at']),
      aiCredits: (credits?['remaining'] as num?)?.toInt(),
      aiCreditsAt: _ms(credits?['at']),
    );
  }

  bool windowUnknown(UsageWindow w, DateTime now) =>
      w.unknown ||
      ((agent == 'codex' || agent == 'antigravity') &&
          w.resetsAt != null &&
          !w.resetsAt!.isAfter(now));

  bool stale(DateTime now) =>
      agent == 'codex' &&
      now.difference(updatedAt) > const Duration(minutes: 5);

  /// 要显示的窗口，和桌面端 planWindows 一致：Grok 有分池时照控制台只列两池，
  /// 总的百分比按 Auto 池折算，远低于两池，并排看着像算错了。
  List<UsageWindow> get shownWindows {
    if (agent != 'grok') return windows;
    final pools = windows.where((w) => w.name.isNotEmpty).toList();
    return pools.isEmpty ? windows : pools;
  }

  /// 首页卡片代表这一家的窗口，和桌面状态栏一致：总额度里有 5 小时就是它；
  /// Grok 优先展示 Auto 池（Grok 模型），没有时再回退到其余池；
  /// 其余只有分池时取用得最多的一池，否则是第一个。Claude 读数里没有 5 小时就是这个窗口里
  /// 还没用过，照样写 5 小时，不换成每周。
  UsageWindow get headWindow {
    final ws = shownWindows;
    if (ws.isEmpty) return const UsageWindow(percent: 0, unknown: true);
    for (final w in ws) {
      if (w.name.isEmpty && WindowKind.of(w.minutes) == WindowKind.fiveHours) {
        return w;
      }
    }
    if (agent == 'claude') return const UsageWindow(percent: 0, minutes: 300);
    if (agent == 'grok') {
      for (final w in ws) {
        if (w.name == 'Auto') return w;
      }
    }
    if (ws.first.name.isEmpty) return ws.first;
    return ws.reduce((a, b) => b.percent > a.percent ? b : a);
  }

  /// 首页卡片代表这一家的窗口列表，和桌面端 headWindows 一致：
  /// Antigravity 取主力模型池，Codex / Claude 取总额度（不含命名分池），
  /// 均按「短期（天/5h）在前、长期（周/月）在后」并排展示最多两个窗口；
  /// Grok（cursor.com 账号）有分池时并排展示 Grok 模型（Auto）和其他模型（API）两档；其余 agent 维持单窗。
  List<UsageWindow> get headWindows {
    if (agent == 'antigravity') {
      final primary = _antigravityPrimaryWindows(shownWindows);
      if (primary.isEmpty) return const [];
      final out = _shortLongWindows(primary);
      return out.isEmpty ? [primary.first] : out;
    }
    if (agent == 'codex' || agent == 'claude') {
      final total = [
        for (final w in shownWindows)
          if (w.name.isEmpty) w,
      ];
      final out = _shortLongWindows(total);
      if (agent == 'claude') {
        final hasShort =
            out.isNotEmpty &&
            (WindowKind.of(out.first.minutes) == WindowKind.fiveHours ||
                WindowKind.of(out.first.minutes) == WindowKind.day);
        if (!hasShort) {
          out.insert(0, const UsageWindow(percent: 0, minutes: 300));
        }
      }
      return out.isEmpty ? [headWindow] : out;
    }
    if (agent == 'grok') {
      final pools = _grokPoolWindows(shownWindows);
      return pools.isEmpty ? [headWindow] : pools;
    }
    if (windows.isEmpty && aiCredits != null) return const [];
    return [headWindow];
  }
}

List<UsageWindow> _grokPoolWindows(List<UsageWindow> ws) {
  UsageWindow? autoW;
  UsageWindow? apiW;
  for (final w in ws) {
    if (w.name == 'Auto' && autoW == null) {
      autoW = w;
    } else if (w.name == 'API' && apiW == null) {
      apiW = w;
    }
  }
  return [?autoW, ?apiW];
}

List<UsageWindow> _shortLongWindows(List<UsageWindow> ws) {
  UsageWindow? shortW;
  UsageWindow? longW;
  for (final w in ws) {
    switch (WindowKind.of(w.minutes)) {
      case WindowKind.day:
        if (shortW == null || WindowKind.of(shortW.minutes) != WindowKind.day) {
          shortW = w;
        }
      case WindowKind.fiveHours:
        shortW ??= w;
      case WindowKind.week:
        if (longW == null || WindowKind.of(longW.minutes) != WindowKind.week) {
          longW = w;
        }
      case WindowKind.month:
        longW ??= w;
      case WindowKind.period:
      case WindowKind.other:
    }
  }
  return [?shortW, ?longW];
}

bool _isAntigravityExtraWindow(UsageWindow w) {
  final id = w.quotaId.trim().toLowerCase();
  if (id.startsWith('3p')) return true;
  final name = w.name.toLowerCase();
  return name.contains('claude') || name.contains('gpt');
}

List<UsageWindow> _antigravityPrimaryWindows(List<UsageWindow> ws) {
  final byId = [
    for (final w in ws)
      if (w.quotaId.trim().toLowerCase().startsWith('gemini')) w,
  ];
  if (byId.isNotEmpty) return byId;
  final byName = [
    for (final w in ws)
      if (w.name.toLowerCase().contains('gemini') &&
          !_isAntigravityExtraWindow(w))
        w,
  ];
  if (byName.isNotEmpty) return byName;
  for (final g in groupAntigravityWindows(ws)) {
    final keep = [
      for (final w in g.windows)
        if (!_isAntigravityExtraWindow(w)) w,
    ];
    if (keep.isNotEmpty) return keep;
  }
  return const [];
}

/// Antigravity 详情里按模型池合并的一组窗口，与桌面端 groupAntigravityWindows 一致。
class UsageWindowGroup {
  const UsageWindowGroup({required this.name, required this.windows});

  final String name;
  final List<UsageWindow> windows;
}

List<UsageWindowGroup> groupAntigravityWindows(List<UsageWindow> ws) {
  final groups = <UsageWindowGroup>[];
  final index = <String, int>{};
  for (final w in ws) {
    if (w.name.isNotEmpty) {
      final i = index[w.name];
      if (i != null) {
        groups[i].windows.add(w);
        continue;
      }
      index[w.name] = groups.length;
    }
    groups.add(UsageWindowGroup(name: w.name, windows: [w]));
  }
  return groups;
}

/// Grok（cursor.com 账号）两池的叫法：Auto 池含 Composer 和 Grok，API 池是其余模型。
String? _grokPool(AppLocalizations l, String name) => switch (name) {
  'Auto' => l.usageGrokModels,
  'API' => l.usageOtherModels,
  _ => null,
};

/// 首页卡片摘要里 Grok 两池的紧凑简称。
String? _grokPoolShort(AppLocalizations l, String name) => switch (name) {
  'Auto' => l.usageGrokModelsShort,
  'API' => l.usageOtherModelsShort,
  _ => null,
};

/// 详情里窗口的名字：分池带上池名，"Fable 每周"；Grok 的两池只写池名，重置时间在同一行。
String windowName(AppLocalizations l, UsageWindow w) {
  if (w.name.isEmpty) return windowLabel(l, w.minutes);
  return _grokPool(l, w.name) ??
      l.usageNamedWindow(w.name, windowLabel(l, w.minutes));
}

String _money(double cents) => '\$${(cents / 100).toStringAsFixed(2)}';

/// planName 照各家网页的叫法把套餐名首字母大写（Codex 给的是 plus、pro）。新的常驻进程已经这样写，
/// 这里兜住还没升级的电脑。
String planName(String s) =>
    s.isEmpty ? s : s[0].toUpperCase() + s.substring(1);

/// 显示的套餐名：月费的 /mo（Cursor 给的原样）按界面语言写。
String planLabel(AppLocalizations l, String plan) =>
    plan.replaceFirst('/mo', l.usagePerMonth);

/// 详情里窗口下面的几行，和桌面端 planFacts 一致。
/// 和整家的读数不是同一份的，后面写上是多久前的。
List<String> usageFacts(
  AppLocalizations l,
  AgentUsage u,
  DateTime now, {
  bool includeCredits = true,
}) {
  String stale(DateTime? at) =>
      at != null && u.updatedAt.difference(at) > const Duration(minutes: 10)
      ? l.usageStaleReading(agoText(l, at, now))
      : '';
  final out = <String>[];
  final od = u.onDemand;
  if (od != null) {
    out.add(
      od.limit > 0
          ? l.usageOnDemandLimited(
              _money(od.used),
              _money(od.limit),
              stale(od.at),
            )
          : l.usageOnDemand(_money(od.used), stale(od.at)),
    );
  }
  if (u.shares.isNotEmpty) {
    final parts = [for (final (n, p) in u.shares) '$n ${p.round()}%'];
    out.add(l.usageShares(parts.join(l.usageListSeparator), stale(u.sharesAt)));
  }
  final rs = u.resets;
  if (rs != null) {
    final exp = u.resetsExpireAt;
    out.add(
      rs > 0 && exp != null
          ? l.usageResetCardsExpiring(rs, monthDay(l, exp), stale(u.resetsAt))
          : l.usageResetCards(rs, stale(u.resetsAt)),
    );
  }
  if (includeCredits) {
    final credit = _creditBalanceText(l, u, now);
    if (credit != null) out.add(credit);
  }
  return out;
}

String? _creditBalanceText(AppLocalizations l, AgentUsage u, DateTime now) {
  final credits = u.aiCredits;
  if (credits == null) return null;
  final at = u.aiCreditsAt;
  final stale =
      at != null && u.updatedAt.difference(at) > const Duration(minutes: 10)
      ? l.usageStaleReading(agoText(l, at, now))
      : '';
  return l.usageAICreditBalance(credits, stale);
}

List<AgentUsage> parseUsages(Map<String, Object?> res) => [
  for (final u in (res['usages'] as List?) ?? const [])
    AgentUsage.fromJson((u as Map).cast<String, Object?>()),
];

/// 读取状态与读数分开：失败时仍保留上次成功读取的时间和数值。
class UsageStatus {
  const UsageStatus({
    this.usages = const [],
    this.codexError = '',
    this.codexReading = false,
    this.codexOff = false,
    this.antigravityReading = false,
  });

  factory UsageStatus.fromJson(Map<String, Object?> res) => UsageStatus(
    usages: parseUsages(res),
    codexError: res['codexError'] as String? ?? '',
    codexReading: res['codexReading'] == true,
    codexOff: res['codexOff'] == true,
    antigravityReading: res['antigravityReading'] == true,
  );

  final List<AgentUsage> usages;
  final String codexError;
  final bool codexReading;
  final bool codexOff;
  final bool antigravityReading;
}

String _usageError(Object error, AppLocalizations l) {
  final raw = error is RpcException ? error.message : '$error';
  if (raw.startsWith('codex: could not read reset credits:') ||
      raw == 'codex: reset credits query timed out') {
    return l.usageCodexDetailsFailed;
  }
  if (raw ==
      'codex: usage requires file auth storage; keyring, auto and ephemeral storage are not supported') {
    return l.usageCodexFileStorageRequired;
  }
  if (const {
    'codex: login expired; run codex login again',
    'codex: not logged in; run codex login',
    'codex: invalid auth.json; run codex login again',
    'codex: usage requires ChatGPT login; run codex login',
    'codex: ChatGPT account ID is missing; run codex login again',
    'codex: unsupported OAuth login; run codex login again',
  }.contains(raw)) {
    return l.usageCodexLoginRequired;
  }
  final friendly = friendlyError(error, l);
  return friendly != raw ? friendly : l.usageCodexReadFailed;
}

List<AgentUsage> _visibleUsages(
  List<AgentUsage> usages,
  String codexError,
  bool codexReading, {
  bool antigravityReading = false,
}) {
  final shown = usages
      .where(
        (u) =>
            u.windows.isNotEmpty ||
            u.aiCredits != null ||
            (u.agent == 'antigravity' &&
                antigravityReading &&
                u.account.isNotEmpty),
      )
      .toList();
  if ((codexError.isNotEmpty || codexReading) &&
      !shown.any((u) => u.agent == 'codex')) {
    shown.add(
      AgentUsage(
        agent: 'codex',
        windows: const [],
        updatedAt: DateTime.fromMillisecondsSinceEpoch(0),
      ),
    );
  }
  return shown;
}

/// 窗口的名字，和桌面端 windowLabel 一致。
String windowLabel(AppLocalizations l, int minutes) {
  const day = 24 * 60;
  switch (WindowKind.of(minutes)) {
    case WindowKind.period:
      return l.usageWindowPeriod;
    case WindowKind.fiveHours:
      return l.usageWindowFiveHours;
    case WindowKind.day:
      return l.usageWindowDay;
    case WindowKind.week:
      return l.usageWindowWeek;
    case WindowKind.month:
      return l.usageWindowMonth;
    case WindowKind.other:
  }
  if (minutes >= day) return l.usageWindowDays((minutes + day ~/ 2) ~/ day);
  return l.usageWindowHours((minutes + 30) ~/ 60);
}

/// 套餐窗口的类别，逻辑按它判断，不比较显示的文字。各家报的长度有几分钟的出入。
enum WindowKind {
  other,
  period, // 不知道长度：本期
  fiveHours,
  day,
  week,
  month;

  static WindowKind of(int minutes) {
    const day = 24 * 60;
    if (minutes == 0) return period;
    if (minutes >= 295 && minutes <= 305) return fiveHours;
    if (minutes >= day - 10 && minutes <= day + 10) return WindowKind.day;
    if (minutes >= 7 * day - 10 && minutes <= 7 * day + 10) return week;
    if (minutes >= 27 * day && minutes <= 32 * day) return month;
    return other;
  }
}

/// 「2 小时 15 分钟后重置」；超过一天写日期。
String resetText(
  AppLocalizations l,
  DateTime? at,
  DateTime now, {
  required bool h24,
}) {
  if (at == null) return '';
  final d = at.difference(now);
  if (d <= Duration.zero) return l.usageResetDone;
  if (d < const Duration(hours: 1)) {
    return l.usageResetsInMinutes(d.inMinutes + 1);
  }
  if (d < const Duration(hours: 24)) {
    final m = d.inMinutes % 60;
    return m == 0
        ? l.usageResetsInHours(d.inHours)
        : l.usageResetsInHoursMinutes(d.inHours, m);
  }
  return l.usageResetsAt(monthDayTime(l, at, h24: h24));
}

String agentTitle(String agent) => switch (agent) {
  'claude' => 'Claude',
  'codex' => 'Codex',
  'grok' => 'Grok',
  'antigravity' => 'Antigravity',
  _ => agent,
};

/// 用到这里用红色：快要被限流了。
const usageUrgent = 80.0;

/// 显示剩余而不是已用，和桌面端各记各的，存在手机上。
final usageRemaining = ValueNotifier<bool>(false);
const _remainingKey = 'usage.remaining';

Future<void> loadUsageMode() async {
  final prefs = await SharedPreferences.getInstance();
  usageRemaining.value = prefs.getBool(_remainingKey) ?? false;
}

Future<void> setUsageRemaining(bool remaining) async {
  usageRemaining.value = remaining;
  final prefs = await SharedPreferences.getInstance();
  await prefs.setBool(_remainingKey, remaining);
}

/// 界面上写的数：已用，或者切到剩余时的 100 减已用。快用完的判断不随切换变。
double shownPercent(UsageWindow w, bool remaining) =>
    remaining ? 100 - w.percent : w.percent;

/// 首页工作区列表上面的用量卡片：每家一行，各窗口一条细进度条。点开看重置时间。
/// 电脑上没有读数、或者电脑上的 Posse 太旧没有这个接口时不显示。
class UsageCard extends StatefulWidget {
  const UsageCard({super.key, required this.model});

  final PosseAppModel model;

  @override
  State<UsageCard> createState() => _UsageCardState();
}

class _UsageCardState extends State<UsageCard> {
  UsageStatus _status = const UsageStatus();
  Timer? _timer;
  Object? _rpc;
  String? _computer;
  // 这台电脑这次连上后拿到过新读数：之后才读出来的缓存不能再盖掉它
  bool _fresh = false;

  @override
  void initState() {
    super.initState();
    widget.model.addListener(_onModel);
    _onModel();
    unawaited(loadUsageMode());
    // 读数只在电脑上的 agent 运行时变，一分钟取一次足够
    _timer = Timer.periodic(const Duration(minutes: 1), (_) {
      if (!appAway) {
        setState(() {});
        _load();
      }
    });
  }

  @override
  void dispose() {
    widget.model.removeListener(_onModel);
    _timer?.cancel();
    super.dispose();
  }

  void _onModel() {
    final id = widget.model.activeId;
    if (id != _computer) {
      _computer = id;
      _fresh = false;
      setState(() => _status = const UsageStatus());
      if (id != null) unawaited(_loadCached(id));
    }
    final rpc = widget.model.rpc;
    if (identical(rpc, _rpc)) return;
    _rpc = rpc;
    // 断线时留着上次的读数：卡片忽有忽无，下面的项目列表会跟着跳
    if (rpc != null) _load();
  }

  /// 上次连这台电脑时的读数先显示出来，连上取到新的再原地换掉，项目列表不会被后出来的卡片顶下去。
  Future<void> _loadCached(String id) async {
    final prefs = await SharedPreferences.getInstance();
    final raw = prefs.getString(_cacheKey(id));
    if (raw == null || !mounted || _computer != id || _fresh) {
      return;
    }
    try {
      final status = UsageStatus.fromJson(
        (jsonDecode(raw) as Map).cast<String, Object?>(),
      );
      setState(() => _status = status);
    } catch (_) {}
  }

  Future<void> _load() async {
    final rpc = widget.model.rpc;
    final id = _computer;
    if (rpc == null || id == null) return;
    try {
      final res = await rpc.call('usage.get', {});
      if (!mounted || !identical(rpc, widget.model.rpc)) return;
      _fresh = true;
      setState(() => _status = UsageStatus.fromJson(res));
      final prefs = await SharedPreferences.getInstance();
      await prefs.setString(_cacheKey(id), jsonEncode(res));
    } catch (e) {
      // 旧版电脑端没有这个接口：不显示卡片。超时、断线这类留着上次的读数
      if (!(e is RpcException && e.missingMethod)) return;
      if (mounted && identical(rpc, widget.model.rpc)) {
        setState(() => _status = const UsageStatus());
      }
      final prefs = await SharedPreferences.getInstance();
      await prefs.remove(_cacheKey(id));
    }
  }

  static String _cacheKey(String computer) => 'usage.cache.$computer';

  /// 手动刷新所有读数；打开详情只补查 Codex，由电脑端限频。
  Future<UsageStatus> _refresh({bool codexOnly = false}) async {
    final rpc = widget.model.rpc;
    if (rpc == null) throw const _NotConnected();
    final res = await rpc.call(
      'usage.refresh',
      codexOnly ? {'agent': 'codex', 'force': false} : {},
      timeout: const Duration(seconds: 50),
    );
    final status = UsageStatus.fromJson(res);
    if (mounted && identical(rpc, widget.model.rpc)) {
      _fresh = true;
      setState(() => _status = status);
      if (_computer case final id?) {
        final prefs = await SharedPreferences.getInstance();
        await prefs.setString(_cacheKey(id), jsonEncode(res));
      }
    }
    return status;
  }

  @override
  Widget build(BuildContext context) => UsageCardView(
    usages: _status.usages,
    codexError: _status.codexError,
    codexReading: _status.codexReading,
    codexOff: _status.codexOff,
    antigravityReading: _status.antigravityReading,
    onRefresh: _refresh,
    onCodexRefresh: () => _refresh(codexOnly: true),
  );
}

/// 刷新时电脑没连上，详情里按界面语言写。
class _NotConnected implements Exception {
  const _NotConnected();
}

/// 卡片的样子，和取数据分开，测试和截图直接给读数。
class UsageCardView extends StatelessWidget {
  const UsageCardView({
    super.key,
    required this.usages,
    this.codexError = '',
    this.codexReading = false,
    this.codexOff = false,
    this.antigravityReading = false,
    this.onRefresh,
    this.onCodexRefresh,
  });

  final List<AgentUsage> usages;
  final Future<UsageStatus> Function()? onRefresh;
  final Future<UsageStatus> Function()? onCodexRefresh;
  final String codexError;
  final bool codexReading;
  final bool codexOff;
  final bool antigravityReading;

  @override
  Widget build(BuildContext context) {
    final shown = _visibleUsages(
      usages,
      codexError,
      codexReading,
      antigravityReading: antigravityReading,
    );
    if (shown.isEmpty) return const SizedBox.shrink();
    final c = PosseColors.of(context);
    return ValueListenableBuilder(
      valueListenable: usageRemaining,
      builder: (context, remaining, _) => _card(context, c, shown, remaining),
    );
  }

  Widget _card(
    BuildContext context,
    PosseColors c,
    List<AgentUsage> shown,
    bool remaining,
  ) {
    return Padding(
      padding: const EdgeInsets.fromLTRB(10, 0, 10, 10),
      child: Material(
        color: c.card,
        borderRadius: BorderRadius.circular(Rd.card),
        clipBehavior: Clip.antiAlias,
        child: InkWell(
          onTap: () => showModalBottomSheet<void>(
            context: context,
            showDragHandle: true,
            isScrollControlled: true,
            useSafeArea: true,
            // 内容多时会铺满全屏：上面留一截遮罩能点掉，拖动把手也不会躲到状态栏下面
            constraints: BoxConstraints(
              maxHeight: MediaQuery.sizeOf(context).height * 0.85,
            ),
            builder: (_) => UsageSheet(
              usages: shown,
              codexError: codexError,
              codexReading: codexReading,
              codexOff: codexOff,
              antigravityReading: antigravityReading,
              onRefresh: onRefresh,
              onCodexRefresh: onCodexRefresh,
            ),
          ),
          child: Padding(
            padding: const EdgeInsets.fromLTRB(14, 10, 10, 10),
            child: Row(
              children: [
                // 只占一行：几家都在时英文也放得下，再多（或字号调大）时横向滑动，不折成两行
                Expanded(
                  child: SingleChildScrollView(
                    scrollDirection: Axis.horizontal,
                    child: Row(
                      children: [
                        for (final (i, u) in shown.indexed) ...[
                          if (i > 0) const SizedBox(width: 12),
                          _UsageChip(usage: u, remaining: remaining),
                        ],
                      ],
                    ),
                  ),
                ),
                ReiconView(
                  Reicons.chevronRight,
                  size: Ic.medium,
                  color: c.faint,
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}

/// 卡片里的一家，和桌面状态栏一致：图标、窗口简称、百分比；Antigravity 并排显示主力池的短期和长期窗口。
class _UsageChip extends StatelessWidget {
  const _UsageChip({required this.usage, required this.remaining});

  final AgentUsage usage;
  final bool remaining;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final now = DateTime.now();
    final heads = usage.headWindows;
    final creditsOnly = heads.isEmpty ? usage.aiCredits : null;
    final windows = heads.isEmpty && creditsOnly == null
        ? const [UsageWindow(percent: 0, unknown: true)]
        : heads;
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        AgentTile(agent: usage.agent, size: Ic.small),
        const SizedBox(width: 4),
        if (creditsOnly != null)
          Text(
            context.l10n.usageAICreditBalance(creditsOnly, ''),
            style: TextStyle(
              fontSize: Fs.small,
              fontWeight: Fw.medium,
              color: c.text,
              fontFeatures: const [FontFeature.tabularFigures()],
            ),
          )
        else
          for (final (i, w) in windows.indexed) ...[
            if (i > 0) const SizedBox(width: 8),
            _UsageChipWindow(
              usage: usage,
              window: w,
              remaining: remaining,
              now: now,
            ),
          ],
        if (usage.stale(now) && usage.updatedAt.millisecondsSinceEpoch > 0) ...[
          const SizedBox(width: 4),
          Text(
            context.l10n.usageOldValue,
            style: TextStyle(fontSize: Fs.small, color: c.muted),
          ),
        ],
      ],
    );
  }
}

class _UsageChipWindow extends StatelessWidget {
  const _UsageChipWindow({
    required this.usage,
    required this.window,
    required this.remaining,
    required this.now,
  });

  final AgentUsage usage;
  final UsageWindow window;
  final bool remaining;
  final DateTime now;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final unknown = usage.windowUnknown(window, now);
    final urgent = !unknown && window.percent >= usageUrgent;
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        Text(
          windowChipShort(context.l10n, window),
          style: TextStyle(fontSize: Fs.small, color: c.muted),
        ),
        const SizedBox(width: 4),
        Text(
          unknown
              ? context.l10n.usagePendingUpdate
              : '${shownPercent(window, remaining).round()}%',
          style: TextStyle(
            fontSize: Fs.small,
            fontWeight: Fw.medium,
            color: urgent ? c.danger : c.text,
            fontFeatures: const [FontFeature.tabularFigures()],
          ),
        ),
      ],
    );
  }
}

/// 卡片摘要里单个窗口的简称，和桌面状态栏一致：Grok 分池写池简称，其余写窗口时长简称。
String windowChipShort(AppLocalizations l, UsageWindow w) =>
    _grokPoolShort(l, w.name) ?? windowShort(l, w.minutes);

/// 窗口简称，和桌面状态栏一致：5h、天、周、月。
String windowShort(AppLocalizations l, int minutes) =>
    switch (WindowKind.of(minutes)) {
      WindowKind.fiveHours => '5h',
      WindowKind.day => l.usageWindowDayShort,
      WindowKind.week => l.usageWindowWeekShort,
      WindowKind.month => l.usageWindowMonthShort,
      _ => windowLabel(l, minutes),
    };

/// 进度条：画已用或剩余的那一段，陶土色，快用完时变红。
class UsageBar extends StatelessWidget {
  const UsageBar({
    super.key,
    required this.percent,
    required this.urgent,
    this.height = 6,
  });

  final double percent;
  final bool urgent;
  final double height;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final p = (percent / 100).clamp(0.0, 1.0);
    return ClipRRect(
      borderRadius: BorderRadius.circular(height / 2),
      child: Stack(
        children: [
          Container(height: height, color: c.fill),
          if (p > 0)
            FractionallySizedBox(
              widthFactor: p < 0.02 ? 0.02 : p,
              child: Container(
                height: height,
                color: urgent ? c.danger : c.accent,
              ),
            ),
        ],
      ),
    );
  }
}

const _segmentStyle = TextStyle(fontSize: Fs.body, fontWeight: Fw.medium);
const _percentStyle = TextStyle(
  fontSize: Fs.small,
  fontWeight: Fw.medium,
  fontFeatures: [FontFeature.tabularFigures()],
);

double _textWidth(BuildContext context, String text, TextStyle style) {
  final painter = TextPainter(
    text: TextSpan(
      text: text,
      style: DefaultTextStyle.of(context).style.merge(style),
    ),
    textDirection: TextDirection.ltr,
    textScaler: MediaQuery.textScalerOf(context),
  )..layout();
  final width = painter.width;
  painter.dispose();
  return width;
}

/// 点开卡片的详情：每家的套餐、各窗口的进度和重置时间、读数时间。
class UsageSheet extends StatefulWidget {
  const UsageSheet({
    super.key,
    required this.usages,
    this.codexError = '',
    this.codexReading = false,
    this.codexOff = false,
    this.antigravityReading = false,
    this.onRefresh,
    this.onCodexRefresh,
  });

  final List<AgentUsage> usages;

  /// 顶栏的刷新按钮，没有时不显示；返回新的读数
  final Future<UsageStatus> Function()? onRefresh;
  final Future<UsageStatus> Function()? onCodexRefresh;
  final String codexError;
  final bool codexReading;
  final bool codexOff;
  final bool antigravityReading;

  @override
  State<UsageSheet> createState() => _UsageSheetState();
}

class _UsageSheetState extends State<UsageSheet> {
  late UsageStatus _status = UsageStatus(
    usages: widget.usages,
    codexError: widget.codexError,
    codexReading: widget.codexReading,
    codexOff: widget.codexOff,
    antigravityReading: widget.antigravityReading,
  );
  Timer? _timer;
  String _codexRefreshError = '';

  @override
  void initState() {
    super.initState();
    _timer = Timer.periodic(const Duration(minutes: 1), (_) {
      if (!appAway) setState(() {});
    });
    if (widget.onCodexRefresh != null && !_status.codexOff) {
      unawaited(_refresh(codexOnly: true));
    }
  }

  @override
  void dispose() {
    _timer?.cancel();
    super.dispose();
  }

  bool _refreshing = false;
  String _error = '';

  Future<void> _refresh({bool codexOnly = false}) async {
    if (codexOnly && _status.codexOff) return;
    setState(() {
      _refreshing = true;
      _error = '';
      _codexRefreshError = '';
    });
    try {
      final status = await (codexOnly
          ? widget.onCodexRefresh!()
          : widget.onRefresh!());
      if (!mounted) return;
      setState(() => _status = status);
    } catch (e) {
      if (!mounted) return;
      // 电脑上的 Posse 太旧没有这个接口时说清楚，别的错误照常写
      final l = context.l10n;
      final old = e is RpcException && e.missingMethod;
      setState(() {
        final message = e is _NotConnected
            ? l.usageNotConnected
            : old
            ? l.usageOldPosse
            : _usageError(e, l);
        if (codexOnly) {
          _codexRefreshError = message;
        } else {
          _error = message;
        }
      });
    } finally {
      if (mounted) setState(() => _refreshing = false);
    }
  }

  @override
  Widget build(BuildContext context) => ValueListenableBuilder(
    valueListenable: usageRemaining,
    builder: (context, remaining, _) => _sheet(context, remaining),
  );

  Widget _sheet(BuildContext context, bool remaining) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final now = DateTime.now();
    final codexError = _codexRefreshError.isNotEmpty
        ? _codexRefreshError
        : _status.codexError;
    final usages = _visibleUsages(
      _status.usages,
      codexError,
      _status.codexReading,
      antigravityReading: _status.antigravityReading,
    );
    // 两列宽度按当前语言最长的文字量，至少是中文排好的宽度，英文的 Remaining 不折行
    final segmentedWidth = math.max<double>(
      128.0,
      2 *
              math.max(
                _textWidth(context, l.usageUsed, _segmentStyle),
                _textWidth(context, l.usageRemaining, _segmentStyle),
              ) +
          28,
    );
    final percentWidth = math.max<double>(
      76.0,
      math.max(
            _textWidth(
              context,
              l.usageShownPercent(l.usageUsed, '100%'),
              _percentStyle,
            ),
            _textWidth(
              context,
              l.usageShownPercent(l.usageRemaining, '100%'),
              _percentStyle,
            ),
          ) +
          2,
    );
    // 滚动区铺到屏幕底边，内容底下垫出安全区：滚到底时最后一行在 Home 条上方，滚动时内容从它后面经过
    final bottom = MediaQuery.paddingOf(context).bottom;
    // 没有时间戳时返回空串，避免空 Text 在 Wrap 里折出空白行。
    String metaFor(AgentUsage u) {
      if ((u.agent == 'codex' &&
              !_status.codexOff &&
              (_status.codexReading || _refreshing)) ||
          (u.agent == 'antigravity' && _status.antigravityReading)) {
        return l.usageReading;
      }
      if (u.updatedAt.millisecondsSinceEpoch == 0) {
        return '';
      }
      return u.stale(now)
          ? l.usageOldReading(agoText(l, u.updatedAt, now))
          : agoText(l, u.updatedAt, now);
    }

    return SingleChildScrollView(
      padding: EdgeInsets.fromLTRB(20, 0, 20, 16 + bottom),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Row(
            children: [
              Expanded(
                child: Text(
                  l.usageTitle,
                  style: TextStyle(
                    fontSize: Fs.title,
                    fontWeight: Fw.bold,
                    color: c.text,
                  ),
                ),
              ),
              if (widget.onRefresh != null) ...[
                // 与右侧 Segmented 保持同一高度（36）、填充底和圆角。
                Tooltip(
                  message: l.commonRefresh,
                  child: Material(
                    color: c.fill,
                    borderRadius: BorderRadius.circular(Rd.input),
                    clipBehavior: Clip.antiAlias,
                    child: InkWell(
                      onTap: _refreshing ? null : _refresh,
                      highlightColor: c.wash,
                      child: SizedBox.square(
                        dimension: 36,
                        child: Center(
                          child: _refreshing
                              ? HexSpinner(size: Ic.small, color: c.muted)
                              : ReiconView(
                                  Reicons.refresh,
                                  size: Ic.medium,
                                  color: c.muted,
                                ),
                        ),
                      ),
                    ),
                  ),
                ),
                const SizedBox(width: 8),
              ],
              SizedBox(
                width: segmentedWidth,
                child: Segmented(
                  labels: [l.usageUsed, l.usageRemaining],
                  selected: remaining ? 1 : 0,
                  onChanged: (i) => setUsageRemaining(i == 1),
                ),
              ),
            ],
          ),
          if (_error.isNotEmpty)
            Padding(
              padding: const EdgeInsets.only(top: 4),
              child: Text(
                _error,
                style: TextStyle(fontSize: Fs.small, color: c.danger),
              ),
            ),
          for (final u in usages) ...[
            const SizedBox(height: 16),
            Row(
              children: [
                AgentTile(agent: u.agent, size: Ic.button),
                const SizedBox(width: 10),
                Expanded(
                  child: Wrap(
                    alignment: WrapAlignment.spaceBetween,
                    crossAxisAlignment: WrapCrossAlignment.center,
                    spacing: 8,
                    runSpacing: 2,
                    children: [
                      Wrap(
                        spacing: 8,
                        runSpacing: 2,
                        crossAxisAlignment: WrapCrossAlignment.center,
                        children: [
                          Text(
                            agentTitle(u.agent),
                            style: TextStyle(
                              fontSize: Fs.body,
                              fontWeight: Fw.medium,
                              color: c.text,
                            ),
                          ),
                          if (u.plan.isNotEmpty)
                            Text(
                              planLabel(l, u.plan),
                              style: TextStyle(
                                fontSize: Fs.small,
                                color: c.muted,
                              ),
                            ),
                        ],
                      ),
                      if (metaFor(u) case final meta when meta.isNotEmpty)
                        Text(
                          meta,
                          style: TextStyle(fontSize: Fs.small, color: c.muted),
                        ),
                    ],
                  ),
                ),
              ],
            ),
            if (u.account.isNotEmpty) ...[
              const SizedBox(height: 2),
              Text(
                u.account,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(fontSize: Fs.small, color: c.muted),
              ),
            ],
            if (u.agent == 'codex' && _status.codexOff) ...[
              const SizedBox(height: 8),
              Text(
                l.usageQueryDisabled,
                style: TextStyle(fontSize: Fs.small, color: c.muted),
              ),
            ],
            if (u.agent == 'codex' && codexError.isNotEmpty) ...[
              const SizedBox(height: 8),
              Text(
                _codexRefreshError.isNotEmpty
                    ? _codexRefreshError
                    : _usageError(codexError, l),
                style: TextStyle(fontSize: Fs.small, color: c.danger),
              ),
            ],
            if (u.agent == 'antigravity') ...[
              for (final (gi, g) in groupAntigravityWindows(
                u.shownWindows,
              ).indexed) ...[
                SizedBox(height: gi == 0 ? 12 : 14),
                if (g.name.isNotEmpty)
                  Text(
                    g.name,
                    style: TextStyle(
                      fontSize: Fs.small,
                      fontWeight: Fw.medium,
                      color: c.muted,
                    ),
                  ),
                for (final (wi, w) in g.windows.indexed) ...[
                  SizedBox(height: wi == 0 && g.name.isNotEmpty ? 6 : 10),
                  ..._windowRows(
                    context,
                    c,
                    l,
                    u,
                    w,
                    windowLabel(l, w.minutes),
                    now,
                    remaining,
                    percentWidth,
                  ),
                ],
              ],
            ] else
              for (final w in u.shownWindows) ...[
                const SizedBox(height: 12),
                ..._windowRows(
                  context,
                  c,
                  l,
                  u,
                  w,
                  windowName(l, w),
                  now,
                  remaining,
                  percentWidth,
                ),
              ],
            for (final f in usageFacts(
              l,
              u,
              now,
              includeCredits: u.agent != 'antigravity',
            )) ...[
              const SizedBox(height: 8),
              Text(
                f,
                style: TextStyle(fontSize: Fs.small, color: c.muted),
              ),
            ],
            if (u.agent == 'antigravity') ...[
              const SizedBox(height: 8),
              _antigravityCreditsRow(c, l, _creditBalanceText(l, u, now)),
            ],
          ],
          const SizedBox(height: 20),
          Text(
            l.usageSheetNote,
            style: TextStyle(
              fontSize: Fs.small,
              color: c.muted,
              height: Lh.body,
            ),
          ),
        ],
      ),
    );
  }

  Widget _antigravityCreditsRow(
    PosseColors c,
    AppLocalizations l,
    String? balanceText,
  ) => Row(
    children: [
      if (balanceText != null)
        Expanded(
          child: Text(
            balanceText,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: TextStyle(fontSize: Fs.small, color: c.muted),
          ),
        )
      else
        const Spacer(),
      const SizedBox(width: 8),
      Material(
        color: c.tint,
        borderRadius: BorderRadius.circular(Rd.button),
        clipBehavior: Clip.antiAlias,
        child: InkWell(
          onTap: () => launchUrl(
            Uri.https('one.google.com', '/ai/activity'),
            mode: LaunchMode.externalApplication,
          ),
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 6),
            child: Text(
              l.usageAICreditActivity,
              style: TextStyle(
                fontSize: Fs.small,
                fontWeight: Fw.medium,
                color: c.accent,
              ),
            ),
          ),
        ),
      ),
    ],
  );

  List<Widget> _windowRows(
    BuildContext context,
    PosseColors c,
    AppLocalizations l,
    AgentUsage u,
    UsageWindow w,
    String title,
    DateTime now,
    bool remaining,
    double percentWidth,
  ) => [
    Row(
      children: [
        Expanded(
          child: Text(
            title,
            style: TextStyle(fontSize: Fs.small, color: c.text),
          ),
        ),
        Text(
          u.windowUnknown(w, now)
              ? ''
              : resetText(l, w.resetsAt, now, h24: use24Hour(context)),
          style: TextStyle(fontSize: Fs.small, color: c.muted),
        ),
      ],
    ),
    // 分池和总额度不是同一份读数（Claude 的 Fable 只在电脑上看 /usage 时更新）；单起一行，免得挤折左边的名字
    if (w.at != null &&
        u.updatedAt.difference(w.at!) > const Duration(minutes: 10))
      Padding(
        padding: const EdgeInsets.only(top: 2),
        child: Text(
          l.usageReadingFrom(agoText(l, w.at!, now)),
          textAlign: TextAlign.end,
          style: TextStyle(fontSize: Fs.small, color: c.muted),
        ),
      ),
    const SizedBox(height: 6),
    Row(
      children: [
        Expanded(
          child: UsageBar(
            percent: u.windowUnknown(w, now) ? 0 : shownPercent(w, remaining),
            urgent: !u.windowUnknown(w, now) && w.percent >= usageUrgent,
          ),
        ),
        const SizedBox(width: 8),
        SizedBox(
          width: percentWidth,
          child: Text(
            u.windowUnknown(w, now)
                ? l.usagePendingUpdate
                : l.usageShownPercent(
                    remaining ? l.usageRemaining : l.usageUsed,
                    '${shownPercent(w, remaining).round()}%',
                  ),
            textAlign: TextAlign.end,
            style: TextStyle(
              fontSize: Fs.small,
              fontWeight: Fw.medium,
              color: !u.windowUnknown(w, now) && w.percent >= usageUrgent
                  ? c.danger
                  : c.text,
              fontFeatures: const [FontFeature.tabularFigures()],
            ),
          ),
        ),
      ],
    ),
  ];
}
