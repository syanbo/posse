import 'dart:async';
import 'dart:convert';
import 'dart:math';

import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter_svg/flutter_svg.dart';

import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import 'reicon.dart';
import 'theme.dart';

part 'winkfold_catalog_gen.dart';

/// 内置 Winkfold 头像在存储与协议中的统一前缀（形如 wf:blocks/cheeky-bleb）。
const winkfoldRefPrefix = 'wf:';

enum WinkfoldPack {
  doodles('doodles'),
  blocks('blocks'),
  profiles('profiles'),
  bloom('bloom'),
  stamps('stamps'),
  pixels('pixels');

  const WinkfoldPack(this.id);
  final String id;

  static const defaultBot = WinkfoldPack.blocks;
  static const defaultPerson = WinkfoldPack.profiles;
  static const defaultHost = WinkfoldPack.stamps;
  static const defaultProject = WinkfoldPack.doodles;

  String label(AppLocalizations l) => switch (this) {
    WinkfoldPack.doodles => l.avatarPackDoodles,
    WinkfoldPack.blocks => l.avatarPackBlocks,
    WinkfoldPack.profiles => l.avatarPackProfiles,
    WinkfoldPack.bloom => l.avatarPackBloom,
    WinkfoldPack.stamps => l.avatarPackStamps,
    WinkfoldPack.pixels => l.avatarPackPixels,
  };
}

class WinkfoldItem {
  const WinkfoldItem({
    required this.id,
    required this.pack,
    required this.slug,
    required this.name,
    required this.defaultBg,
  });

  final String id;
  final WinkfoldPack pack;
  final String slug;
  final String name;
  final String defaultBg;

  String get ref => '$winkfoldRefPrefix$id';
  String get assetPath => 'assets/winkfold/${pack.id}/$slug.svg';
}

abstract final class Winkfold {
  static final _rand = Random();
  static final Map<String, WinkfoldItem> _byId = {
    for (final it in _winkfoldCatalog) it.id: it,
  };
  static final Map<WinkfoldPack, List<WinkfoldItem>> _byPack = {
    for (final p in WinkfoldPack.values)
      p: List.unmodifiable(_winkfoldCatalog.where((it) => it.pack == p)),
  };

  static List<WinkfoldItem> get all => _winkfoldCatalog;

  static List<WinkfoldItem> inPack(WinkfoldPack pack) =>
      _byPack[pack] ?? const [];

  static WinkfoldItem? lookup(String id) => _byId[id.trim()];

  static WinkfoldItem? parseRef(String ref) {
    final s = ref.trim();
    if (!s.startsWith(winkfoldRefPrefix)) return null;
    return _byId[s.substring(winkfoldRefPrefix.length)];
  }

  static bool validRef(String ref) => parseRef(ref) != null;

  /// 与 Go 端 internal/winkfold.Default 严格一致的 FNV-1a 32-bit 哈希，保证同一 ID 双端同图。
  static WinkfoldItem defaultFor(WinkfoldPack pack, String seed) {
    final items = _byPack[pack] ?? _winkfoldCatalog;
    final idx = _fnv1a32(seed.trim()) % items.length;
    return items[idx];
  }

  static WinkfoldItem resolve(String ref, WinkfoldPack pack, String seed) =>
      parseRef(ref) ?? defaultFor(pack, seed);

  static WinkfoldItem random(WinkfoldPack pack, {String excludeRef = ''}) {
    final items = _byPack[pack] ?? _winkfoldCatalog;
    if (items.length <= 1) return items.first;
    final ex = parseRef(excludeRef)?.id ?? '';
    var idx = _rand.nextInt(items.length);
    if (items[idx].id == ex) {
      idx = (idx + 1 + _rand.nextInt(items.length - 1)) % items.length;
    }
    return items[idx];
  }

  static int _fnv1a32(String input) {
    final bytes = utf8.encode(input);
    var h = 0x811c9dc5;
    for (final b in bytes) {
      h ^= b;
      h = (h * 0x01000193) & 0xffffffff;
    }
    return h;
  }
}

/// 绘制离线内置的 Winkfold 静态 SVG 头像。
class WinkfoldAvatar extends StatelessWidget {
  const WinkfoldAvatar({
    super.key,
    required this.item,
    required this.size,
    this.round = true,
    this.radius,
  });

  final WinkfoldItem item;
  final double size;
  final bool round;
  final double? radius;

  @override
  Widget build(BuildContext context) {
    final pic = SvgPicture.asset(
      item.assetPath,
      width: size,
      height: size,
      fit: BoxFit.contain,
      semanticsLabel: item.name,
    );
    if (round) {
      return ClipOval(
        child: SizedBox.square(dimension: size, child: pic),
      );
    }
    return ClipRRect(
      borderRadius: BorderRadius.circular(radius ?? Rd.small),
      child: SizedBox.square(dimension: size, child: pic),
    );
  }
}

/// 缓存通过 `bot.avatar` 拉取的自定义上传机器人 PNG 头像（按内容 sha 去重）。
abstract final class BotAvatars {
  static const keep = 64;
  static final _bytes = <String, Uint8List>{};
  static final _loading = <String, Future<Uint8List?>>{};

  static Uint8List? peek(String sha) {
    final hit = _bytes.remove(sha);
    if (hit != null) _bytes[sha] = hit;
    return hit;
  }

  static Future<Uint8List?> get(
    Future<Map<String, Object?>> Function(String, Map<String, Object?>) call,
    String sha,
  ) {
    final hit = peek(sha);
    if (hit != null) return Future.value(hit);
    final pending = _loading[sha];
    if (pending != null) return pending;
    final next = _load(call, sha);
    _loading[sha] = next;
    next.whenComplete(() {
      if (identical(_loading[sha], next)) _loading.remove(sha);
    });
    return next;
  }

  static Future<Uint8List?> _load(
    Future<Map<String, Object?>> Function(String, Map<String, Object?>) call,
    String sha,
  ) async {
    try {
      final r = await call('bot.avatar', {'sha': sha});
      final bytes = rpcBytes(r['data']);
      if (bytes.isEmpty) return null;
      _bytes[sha] = bytes;
      while (_bytes.length > keep) {
        _bytes.remove(_bytes.keys.first);
      }
      return bytes;
    } catch (_) {
      return null;
    }
  }

  @visibleForTesting
  static void clear() {
    _bytes.clear();
    _loading.clear();
  }
}

/// 机器人圆形头像：支持内置 Winkfold 引用、自定义上传 PNG（经 bot.avatar 拉取），未自定义时按 botId 确定性分配。
class BotAvatar extends StatefulWidget {
  const BotAvatar({
    super.key,
    required this.botId,
    required this.name,
    required this.avatar,
    required this.size,
    this.call,
    this.lark = false,
  });

  final String botId;
  final String name;
  final String avatar;
  final double size;
  final Future<Map<String, Object?>> Function(String, Map<String, Object?>)?
  call;
  final bool lark;

  @override
  State<BotAvatar> createState() => _BotAvatarState();
}

class _BotAvatarState extends State<BotAvatar> {
  Uint8List? _bytes;

  bool get _isCustomSha =>
      widget.avatar.isNotEmpty && !Winkfold.validRef(widget.avatar);

  @override
  void initState() {
    super.initState();
    _fetch();
  }

  @override
  void didUpdateWidget(BotAvatar old) {
    super.didUpdateWidget(old);
    if (old.avatar != widget.avatar || (old.call == null && widget.call != null)) {
      _fetch();
    }
  }

  void _fetch() {
    if (!_isCustomSha) {
      _bytes = null;
      return;
    }
    final sha = widget.avatar;
    _bytes = BotAvatars.peek(sha);
    final call = widget.call;
    if (_bytes != null || call == null) return;
    unawaited(
      BotAvatars.get(call, sha).then((b) {
        if (mounted && widget.avatar == sha) setState(() => _bytes = b);
      }),
    );
  }

  @override
  Widget build(BuildContext context) {
    final seed = widget.botId.isNotEmpty ? widget.botId : widget.name;
    final fallback = WinkfoldAvatar(
      item: Winkfold.resolve(widget.avatar, WinkfoldPack.defaultBot, seed),
      size: widget.size,
      round: true,
    );
    final Widget core;
    final data = _bytes;
    if (_isCustomSha && data != null) {
      core = ClipOval(
        child: Image.memory(
          data,
          width: widget.size,
          height: widget.size,
          fit: BoxFit.cover,
          gaplessPlayback: true,
          errorBuilder: (_, _, _) => fallback,
        ),
      );
    } else {
      core = fallback;
    }
    if (!widget.lark) return core;
    final c = PosseColors.of(context);
    final dot = (widget.size * 0.34).clamp(7.0, 11.0);
    return SizedBox.square(
      dimension: widget.size,
      child: Stack(
        clipBehavior: Clip.none,
        children: [
          core,
          Positioned(
            right: -1,
            bottom: -1,
            child: Container(
              width: dot,
              height: dot,
              decoration: BoxDecoration(
                color: c.sage,
                shape: BoxShape.circle,
                border: Border.all(color: c.card, width: 1.5),
              ),
            ),
          ),
        ],
      ),
    );
  }
}

/// SSH 远端电脑图标：优先自定义文字/Emoji、选中内置 Winkfold 头像，未自定义时按主机 ID 确定性分配。
class RemoteHostAvatar extends StatelessWidget {
  const RemoteHostAvatar({
    super.key,
    required this.id,
    required this.name,
    required this.target,
    required this.icon,
    required this.avatar,
    required this.size,
  });

  final String id;
  final String name;
  final String target;
  final String icon;
  final String avatar;
  final double size;

  @override
  Widget build(BuildContext context) {
    final c = PosseColors.of(context);
    final txt = icon.trim();
    if (txt.isNotEmpty) {
      return SizedBox.square(
        dimension: size,
        child: FittedBox(
          fit: BoxFit.scaleDown,
          child: Text(
            txt,
            maxLines: 1,
            style: TextStyle(fontSize: size * 0.85, color: c.accent, height: 1),
          ),
        ),
      );
    }
    final seed = id.isNotEmpty ? id : (target.isNotEmpty ? target : name);
    return WinkfoldAvatar(
      item: Winkfold.resolve(avatar, WinkfoldPack.defaultHost, seed),
      size: size,
      round: false,
      radius: Rd.small,
    );
  }
}

/// 弹出内置 Winkfold 头像选择面板（支持全部 6 套风格切换与随机挑选）。
Future<String?> showWinkfoldPickerSheet(
  BuildContext context, {
  required String currentRef,
  required WinkfoldPack defaultPack,
  bool round = true,
}) {
  return showModalBottomSheet<String>(
    context: context,
    isScrollControlled: true,
    showDragHandle: true,
    builder: (ctx) => _WinkfoldPickerSheet(
      currentRef: currentRef,
      defaultPack: defaultPack,
      round: round,
    ),
  );
}

class _WinkfoldPickerSheet extends StatefulWidget {
  const _WinkfoldPickerSheet({
    required this.currentRef,
    required this.defaultPack,
    required this.round,
  });

  final String currentRef;
  final WinkfoldPack defaultPack;
  final bool round;

  @override
  State<_WinkfoldPickerSheet> createState() => _WinkfoldPickerSheetState();
}

class _WinkfoldPickerSheetState extends State<_WinkfoldPickerSheet> {
  late WinkfoldPack _pack;

  @override
  void initState() {
    super.initState();
    _pack = Winkfold.parseRef(widget.currentRef)?.pack ?? widget.defaultPack;
  }

  @override
  Widget build(BuildContext context) {
    final l = context.l10n;
    final c = PosseColors.of(context);
    final items = Winkfold.inPack(_pack);
    final selectedId = Winkfold.parseRef(widget.currentRef)?.id;

    return SafeArea(
      child: SizedBox(
        height: MediaQuery.sizeOf(context).height * 0.62,
        child: Column(
          children: [
            Padding(
              padding: const EdgeInsets.fromLTRB(16, 0, 8, 8),
              child: Row(
                children: [
                  Expanded(
                    child: Text(
                      l.avatarPresetTitle,
                      style: TextStyle(
                        fontSize: Fs.title,
                        fontWeight: Fw.medium,
                        color: c.text,
                      ),
                    ),
                  ),
                  IconButton(
                    tooltip: l.avatarPresetRandom,
                    onPressed: () {
                      final next = Winkfold.random(
                        _pack,
                        excludeRef: widget.currentRef,
                      );
                      Navigator.of(context).pop(next.ref);
                    },
                    icon: ReiconView(
                      Reicons.refresh,
                      size: Ic.medium,
                      color: c.accent,
                    ),
                  ),
                ],
              ),
            ),
            SizedBox(
              height: 32,
              child: ListView.separated(
                padding: const EdgeInsets.symmetric(horizontal: 16),
                scrollDirection: Axis.horizontal,
                itemCount: WinkfoldPack.values.length,
                separatorBuilder: (_, _) => const SizedBox(width: 6),
                itemBuilder: (context, i) {
                  final pk = WinkfoldPack.values[i];
                  final active = pk == _pack;
                  return Material(
                    color: active ? c.tint : c.fill,
                    borderRadius: BorderRadius.circular(Rd.button),
                    child: InkWell(
                      borderRadius: BorderRadius.circular(Rd.button),
                      onTap: () => setState(() => _pack = pk),
                      child: Container(
                        alignment: Alignment.center,
                        padding: const EdgeInsets.symmetric(horizontal: 12),
                        decoration: BoxDecoration(
                          borderRadius: BorderRadius.circular(Rd.button),
                          border: Border.all(
                            color: active ? c.accent : Colors.transparent,
                            width: 1,
                          ),
                        ),
                        child: Text(
                          pk.label(l),
                          style: TextStyle(
                            fontSize: Fs.small,
                            fontWeight: Fw.medium,
                            color: active ? c.accent : c.muted,
                          ),
                        ),
                      ),
                    ),
                  );
                },
              ),
            ),
            const SizedBox(height: 12),
            Expanded(
              child: GridView.builder(
                padding: const EdgeInsets.fromLTRB(16, 0, 16, 20),
                gridDelegate: const SliverGridDelegateWithMaxCrossAxisExtent(
                  maxCrossAxisExtent: 72,
                  mainAxisSpacing: 10,
                  crossAxisSpacing: 10,
                ),
                itemCount: items.length,
                itemBuilder: (context, i) {
                  final it = items[i];
                  final selected = it.id == selectedId;
                  return Tooltip(
                    message: it.name,
                    child: InkWell(
                      borderRadius: BorderRadius.circular(Rd.button),
                      onTap: () => Navigator.of(context).pop(it.ref),
                      child: Container(
                        decoration: BoxDecoration(
                          color: selected ? c.tint : c.wash,
                          borderRadius: BorderRadius.circular(Rd.button),
                          border: Border.all(
                            color: selected ? c.accent : c.line,
                            width: selected ? 1.5 : 0.5,
                          ),
                        ),
                        alignment: Alignment.center,
                        child: WinkfoldAvatar(
                          item: it,
                          size: Ic.hero,
                          round: widget.round,
                        ),
                      ),
                    ),
                  );
                },
              ),
            ),
          ],
        ),
      ),
    );
  }
}
