import 'dart:async';
import 'dart:math';

import 'package:flutter/material.dart';

import '../app_state.dart';
import '../l10n/l10n.dart';
import '../protocol/rpc.dart';
import '../ui/loading.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import '../workspace/models.dart';
import 'api.dart';
import 'models.dart';
import 'room.dart';
import '../ui/reicon.dart';

String _pickerWorktreeLabel(WorktreeRow row) {
  if (row.repo.isEmpty || row.name == row.repo) return row.name;
  return '${row.repo} / ${row.name}';
}

/// 为指定机器人选择工作项目并创建一条新的并行 1:1 会话（bot.chat.create）。
/// 取消选择返回 null；若当前无非草稿工作区则直接按默认工作区创建。
Future<DiscJson?> createBotParallelChat(
  BuildContext context,
  PosseAppModel model,
  DiscJson bot,
) async {
  final botId = discText(bot, 'id');
  if (botId.isEmpty) return null;
  final worktrees = model.worktrees.where((w) => !w.isChat).toList();
  String? pickedWs = '';
  if (worktrees.isNotEmpty) {
    final l = context.l10n;
    final c = PosseColors.of(context);
    final defWsId = discText(bot, 'defaultWorkspaceId');
    final defRow = defWsId.isEmpty
        ? null
        : worktrees.where((w) => w.workspaceId == defWsId).firstOrNull;
    final defLabel = defRow != null
        ? l.botsDefaultWorkspace(_pickerWorktreeLabel(defRow))
        : l.botsAutoWorkspace;
    pickedWs = await showModalBottomSheet<String>(
      context: context,
      showDragHandle: true,
      builder: (sheetCtx) {
        return SafeArea(
          child: ListView(
            shrinkWrap: true,
            padding: const EdgeInsets.only(bottom: 16),
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(16, 4, 16, 8),
                child: Text(
                  l.botsNewParallelChat,
                  style: TextStyle(
                    fontSize: Fs.title,
                    fontWeight: Fw.bold,
                    color: c.text,
                  ),
                ),
              ),
              ListTile(
                key: const ValueKey('bot-new-chat-default-ws'),
                leading: ReiconView(
                  Reicons.bot,
                  size: Ic.medium,
                  color: c.accent,
                ),
                title: Text(defLabel),
                onTap: () => Navigator.of(sheetCtx).pop(''),
              ),
              for (final w in worktrees)
                ListTile(
                  leading: ReiconView(
                    Reicons.folder,
                    size: Ic.medium,
                    color: c.muted,
                  ),
                  title: Text(_pickerWorktreeLabel(w)),
                  onTap: () => Navigator.of(sheetCtx).pop(w.workspaceId),
                ),
            ],
          ),
        );
      },
    );
    if (pickedWs == null || !context.mounted) return null;
  }
  final res = await DiscussionApi(model).callRpc('bot.chat.create', {
    'id': botId,
    if (pickedWs.isNotEmpty) 'workspaceId': pickedWs,
  });
  final disc = discMap(res['discussion']);
  return discText(disc, 'key').isEmpty ? null : disc;
}

class DiscussionsScreen extends StatefulWidget {
  const DiscussionsScreen({
    super.key,
    required this.model,
    this.archived = false,
  });
  final PosseAppModel model;

  /// 只列归档的（从列表底部「已归档」进来）。
  final bool archived;
  @override
  State<DiscussionsScreen> createState() => _DiscussionsScreenState();
}

class _DiscussionsScreenState extends State<DiscussionsScreen>
    with WidgetsBindingObserver {
  late final api = DiscussionApi(widget.model);
  Timer? timer;
  List<DiscJson> items = [];
  List<DiscJson> botItems = [];
  List<DiscJson> orphanLark = [];
  bool botMode = false;
  bool botListUnsupported = false;
  bool openingBot = false;
  final reads = <String, int>{};
  String self = '';
  int seq = 0;
  bool busy = false, loaded = false, foreground = true;
  bool get archived => widget.archived;
  Object? error;
  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    unawaited(load());
    timer = Timer.periodic(const Duration(seconds: 2), (_) {
      if (foreground && ModalRoute.of(context)?.isCurrent == true) {
        unawaited(load());
      }
    });
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    foreground = state == AppLifecycleState.resumed;
    if (foreground) unawaited(load());
  }

  @override
  void dispose() {
    timer?.cancel();
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  Future<void> load() async {
    if (busy) return;
    if (!api.connected && loaded) {
      if (mounted) setState(() {});
      return;
    }
    busy = true;
    try {
      // 优先使用新版 bot.chat.list（返回全部机器人 1:1 直聊 + 归属飞书同事群，彻底过滤旧多人群聊）；
      // 若对端是旧桌面版不支持该方法，则优雅降级到 discussion.list。
      if (!archived && !botListUnsupported) {
        try {
          final res = await api.callRpc('bot.chat.list', {});
          if (res.containsKey('items')) {
            final bots = discList(res['items']);
            final orphans = discList(res['unassignedLark']);
            final readNext = <String, int>{};
            Future<void> readKey(DiscJson? d) async {
              if (d == null || d.isEmpty) return;
              final key = discText(d, 'key');
              if (key.isEmpty) return;
              final saved = await DiscussionStorage(
                api.computer ?? '',
                key,
              ).read();
              readNext[key] = discInt(saved, 'read');
            }

            for (final it in bots) {
              for (final chat in botChatsOf(it)) {
                await readKey(chat);
              }
              for (final g in discList(it['larkGroups'])) {
                await readKey(discMap(g['discussion']));
              }
            }
            for (final o in orphans) {
              await readKey(o);
            }
            if (!mounted) return;
            setState(() {
              botMode = true;
              botItems = bots;
              orphanLark = orphans;
              seq = discInt(res, 'seq');
              self = discText(res, 'self');
              reads.addAll(readNext);
              error = null;
              loaded = true;
            });
            return;
          }
        } on RpcException catch (e) {
          if (!e.missingMethod) rethrow;
          botListUnsupported = true;
        }
      }

      final result = await api.call('list', {'since': seq});
      final next = result.containsKey('items')
          ? discList(result['items'])
          : items;
      final readNext = <String, int>{};
      for (final item in next) {
        final key = discText(item, 'key');
        final saved = await DiscussionStorage(api.computer ?? '', key).read();
        readNext[key] = discInt(saved, 'read');
      }
      if (!mounted) return;
      setState(() {
        botMode = false;
        items = next;
        seq = discInt(result, 'seq');
        self = discText(result, 'self');
        reads.addAll(readNext);
        loaded = true;
      });
    } catch (e) {
      if (mounted) {
        setState(() {
          error = e;
          loaded = true;
        });
      }
    } finally {
      busy = false;
    }
  }

  Future<void> openBotDirect(DiscJson item) async {
    if (openingBot) return;
    final chats = botChatsOf(item);
    if (chats.isNotEmpty) {
      await open(chats.first);
      return;
    }
    final bot = discMap(item['bot']).isNotEmpty
        ? discMap(item['bot'])
        : discMap(item['role']);
    final id = discText(bot, 'id');
    if (id.isEmpty) return;
    openingBot = true;
    try {
      final res = await api.callRpc('bot.chat.open', {'id': id});
      final disc = discMap(res['discussion']);
      if (!mounted || discText(disc, 'key').isEmpty) return;
      await open(disc);
    } catch (e) {
      if (mounted) setState(() => error = e);
    } finally {
      openingBot = false;
    }
  }

  Future<void> newBotChat(DiscJson item) async {
    if (openingBot) return;
    final bot = discMap(item['bot']).isNotEmpty
        ? discMap(item['bot'])
        : discMap(item['role']);
    if (discText(bot, 'id').isEmpty) return;
    openingBot = true;
    try {
      final disc = await createBotParallelChat(context, widget.model, bot);
      if (!mounted || disc == null) return;
      await open(disc);
    } catch (e) {
      if (mounted) setState(() => error = e);
    } finally {
      openingBot = false;
    }
  }

  int _readOf(String key) {
    if (key.isEmpty) return 0;
    return max(reads[key] ?? 0, widget.model.botChatReads[key] ?? 0);
  }

  Future<void> open(DiscJson item) async {
    await Navigator.push<void>(
      context,
      MaterialPageRoute(
        builder: (_) =>
            DiscussionRoom(api: api, room: discText(item, 'key'), self: self),
      ),
    );
    if (mounted) setState(() {});
    await load();
  }

  /// 列表里的时间：今天写钟点，更早写日期。
  String stamp(DiscJson last) {
    final time = DateTime.tryParse(discText(last, 'createdAt'))?.toLocal();
    if (time == null) return '';
    final now = DateTime.now();
    final l = context.l10n;
    final h24 = use24Hour(context);
    return time.year == now.year &&
            time.month == now.month &&
            time.day == now.day
        ? clockTime(l, time, h24: h24)
        : monthDayTime(l, time, h24: h24);
  }

  Widget row(DiscJson row) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final last = discMap(row['last']);
    final read = _readOf(discText(row, 'key'));
    final unread = discInt(row, 'msgSeq') > read;
    final mentioned = discInt(row, 'mentionSeq') > read;
    final questions = discInt(row, 'questions') > 0;
    final author = discText(last, 'authorName');
    final body = discText(last, 'body').replaceAll('\n', ' ');
    return InkWell(
      onTap: () => open(row),
      highlightColor: c.wash,
      child: Padding(
        padding: const EdgeInsets.fromLTRB(16, 12, 14, 12),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Row(
              children: [
                Expanded(
                  child: Text(
                    discText(row, 'title'),
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(
                      fontSize: Fs.body,
                      fontWeight: unread ? Fw.bold : Fw.medium,
                      color: c.text,
                    ),
                  ),
                ),
                const SizedBox(width: 8),
                Text(
                  stamp(last),
                  style: TextStyle(fontSize: Fs.small, color: c.faint),
                ),
              ],
            ),
            const SizedBox(height: 4),
            Row(
              children: [
                Expanded(
                  child: Text(
                    questions
                        ? l.discWaiting
                        : author.isEmpty
                        ? body
                        : '$author: $body',
                    maxLines: 2,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(
                      fontSize: Fs.small,
                      height: Lh.body,
                      color: questions ? c.honey : c.muted,
                    ),
                  ),
                ),
                if (mentioned)
                  Padding(
                    padding: const EdgeInsets.only(left: 8),
                    child: Container(
                      padding: const EdgeInsets.symmetric(
                        horizontal: 6,
                        vertical: 2,
                      ),
                      decoration: BoxDecoration(
                        color: c.soft(c.accent),
                        borderRadius: BorderRadius.circular(Rd.small),
                      ),
                      child: Text(
                        l.discAtYou,
                        style: TextStyle(fontSize: Fs.small, color: c.accent),
                      ),
                    ),
                  )
                else if (unread)
                  Padding(
                    padding: const EdgeInsets.only(left: 8),
                    child: Container(
                      width: 8,
                      height: 8,
                      decoration: BoxDecoration(
                        color: c.accent,
                        shape: BoxShape.circle,
                      ),
                    ),
                  ),
              ],
            ),
          ],
        ),
      ),
    );
  }

  Widget _workspacePill(PosseColors c, String label) => Container(
    padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
    decoration: BoxDecoration(
      color: c.wash,
      borderRadius: BorderRadius.circular(Rd.small),
    ),
    child: Text(
      label,
      maxLines: 1,
      overflow: TextOverflow.ellipsis,
      style: TextStyle(fontSize: Fs.tiny, color: c.muted),
    ),
  );

  Widget botRow(DiscJson item) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final role = discMap(item['bot']).isNotEmpty
        ? discMap(item['bot'])
        : discMap(item['role']);
    final botId = discText(role, 'id');
    final chats = botChatsOf(item);
    final multi = chats.length > 1;
    final dm = chats.isNotEmpty ? chats.first : <String, Object?>{};
    final hasDm = dm.isNotEmpty;
    final last = hasDm ? discMap(dm['last']) : <String, Object?>{};
    final read = hasDm ? _readOf(discText(dm, 'key')) : 0;
    final unread =
        !multi && hasDm && discInt(dm, 'msgSeq') > read;
    final anyUnread = chats.any(
      (ch) => discInt(ch, 'msgSeq') > _readOf(discText(ch, 'key')),
    );
    final questions = !multi && hasDm && discInt(dm, 'questions') > 0;
    final larkDmName = discText(item, 'larkDmAppName');
    final wsLabel = !multi && hasDm ? botChatWorkspaceLabel(dm) : '';
    final body = discText(last, 'body').replaceAll('\n', ' ');
    final desc = discText(role, 'description');
    final preview = questions
        ? l.discWaiting
        : body.isNotEmpty
        ? body
        : desc.isNotEmpty
        ? desc
        : l.botStartChat;

    return InkWell(
      onTap: () => openBotDirect(item),
      highlightColor: c.wash,
      child: Padding(
        padding: const EdgeInsets.fromLTRB(16, 12, 8, 12),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Row(
              children: [
                Expanded(
                  child: Row(
                    children: [
                      Flexible(
                        child: Text(
                          discText(role, 'name'),
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: TextStyle(
                            fontSize: Fs.body,
                            fontWeight: (multi ? anyUnread : unread)
                                ? Fw.bold
                                : Fw.medium,
                            color: c.text,
                          ),
                        ),
                      ),
                      if (larkDmName.isNotEmpty)
                        Padding(
                          padding: const EdgeInsets.only(left: 6),
                          child: Container(
                            padding: const EdgeInsets.symmetric(
                              horizontal: 6,
                              vertical: 2,
                            ),
                            decoration: BoxDecoration(
                              color: c.soft(c.sage),
                              borderRadius: BorderRadius.circular(Rd.small),
                            ),
                            child: Text(
                              l.botLarkDm,
                              style: TextStyle(
                                fontSize: Fs.small,
                                color: c.sage,
                              ),
                            ),
                          ),
                        ),
                      if (multi)
                        Padding(
                          padding: const EdgeInsets.only(left: 6),
                          child: _workspacePill(
                            c,
                            l.botsChatCount(chats.length),
                          ),
                        ),
                    ],
                  ),
                ),
                if (!multi && hasDm) ...[
                  const SizedBox(width: 8),
                  Text(
                    stamp(last),
                    style: TextStyle(fontSize: Fs.small, color: c.faint),
                  ),
                ],
                if (botId.isNotEmpty)
                  IconButton(
                    key: ValueKey('disc-bot-new-$botId'),
                    tooltip: l.botsNewParallelChat,
                    padding: const EdgeInsets.all(6),
                    constraints: const BoxConstraints(
                      minWidth: 32,
                      minHeight: 32,
                    ),
                    onPressed: () => unawaited(newBotChat(item)),
                    icon: ReiconView(
                      Reicons.add,
                      size: Ic.small,
                      color: c.muted,
                    ),
                  ),
              ],
            ),
            if (!multi) ...[
              const SizedBox(height: 4),
              Padding(
                padding: const EdgeInsets.only(right: 6),
                child: Row(
                  children: [
                    if (wsLabel.isNotEmpty) ...[
                      _workspacePill(c, wsLabel),
                      const SizedBox(width: 6),
                    ],
                    Expanded(
                      child: Text(
                        preview,
                        maxLines: 2,
                        overflow: TextOverflow.ellipsis,
                        style: TextStyle(
                          fontSize: Fs.small,
                          height: Lh.body,
                          color: questions ? c.honey : c.muted,
                        ),
                      ),
                    ),
                    if (unread)
                      Padding(
                        padding: const EdgeInsets.only(left: 8),
                        child: Container(
                          width: 8,
                          height: 8,
                          decoration: BoxDecoration(
                            color: c.accent,
                            shape: BoxShape.circle,
                          ),
                        ),
                      ),
                  ],
                ),
              ),
            ],
          ],
        ),
      ),
    );
  }

  Widget botChatRow(DiscJson chat) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final key = discText(chat, 'key');
    final last = discMap(chat['last']);
    final read = _readOf(key);
    final unread = discInt(chat, 'msgSeq') > read;
    final questions = discInt(chat, 'questions') > 0;
    final wsLabel = botChatWorkspaceLabel(chat);
    final body = discText(last, 'body').replaceAll('\n', ' ');
    final preview = questions ? l.discWaiting : body;
    return InkWell(
      onTap: () => open(chat),
      highlightColor: c.wash,
      child: Padding(
        padding: const EdgeInsets.fromLTRB(32, 8, 14, 8),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Row(
              children: [
                Expanded(
                  child: Text(
                    discText(chat, 'title'),
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(
                      fontSize: Fs.small,
                      fontWeight: unread ? Fw.bold : Fw.medium,
                      color: c.text,
                    ),
                  ),
                ),
                const SizedBox(width: 8),
                Text(
                  stamp(last),
                  style: TextStyle(fontSize: Fs.tiny, color: c.faint),
                ),
              ],
            ),
            if (wsLabel.isNotEmpty || preview.isNotEmpty) ...[
              const SizedBox(height: 4),
              Row(
                children: [
                  if (wsLabel.isNotEmpty) ...[
                    _workspacePill(c, wsLabel),
                    const SizedBox(width: 6),
                  ],
                  Expanded(
                    child: Text(
                      preview,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                        fontSize: Fs.small,
                        color: questions ? c.honey : c.muted,
                      ),
                    ),
                  ),
                  if (unread)
                    Padding(
                      padding: const EdgeInsets.only(left: 8),
                      child: Container(
                        width: 7,
                        height: 7,
                        decoration: BoxDecoration(
                          color: c.accent,
                          shape: BoxShape.circle,
                        ),
                      ),
                    ),
                ],
              ),
            ],
          ],
        ),
      ),
    );
  }

  Widget botGroupRow(DiscJson grp) {
    final c = PosseColors.of(context);
    final l = context.l10n;
    final disc = discMap(grp['discussion']);
    final key = discText(disc, 'key');
    final read = _readOf(key);
    final unread = discInt(disc, 'msgSeq') > read;
    final name = discText(grp, 'chatName');
    return InkWell(
      onTap: () => open(disc),
      highlightColor: c.wash,
      child: Padding(
        padding: const EdgeInsets.fromLTRB(32, 8, 14, 8),
        child: Row(
          children: [
            Container(
              padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
              decoration: BoxDecoration(
                color: c.soft(c.accent),
                borderRadius: BorderRadius.circular(Rd.small),
              ),
              child: Text(
                l.botLarkGroup,
                style: TextStyle(fontSize: Fs.small, color: c.accent),
              ),
            ),
            const SizedBox(width: 8),
            Expanded(
              child: Text(
                name,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(
                  fontSize: Fs.small,
                  fontWeight: unread ? Fw.bold : Fw.medium,
                  color: c.muted,
                ),
              ),
            ),
            if (unread)
              Container(
                width: 8,
                height: 8,
                decoration: BoxDecoration(
                  color: c.accent,
                  shape: BoxShape.circle,
                ),
              ),
          ],
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final l = context.l10n;
    final legacyRows = items
        .where((x) => (x['status'] == 'archived') == archived)
        .toList();
    final botEntries = <Widget>[];
    if (botMode) {
      for (final item in botItems) {
        botEntries.add(botRow(item));
        final chats = botChatsOf(item);
        if (chats.length > 1) {
          for (final ch in chats) {
            botEntries.add(botChatRow(ch));
          }
        }
        for (final g in discList(item['larkGroups'])) {
          final d = discMap(g['discussion']);
          if (d.isNotEmpty && discText(d, 'key').isNotEmpty) {
            botEntries.add(botGroupRow(g));
          }
        }
      }
      for (final o in orphanLark) {
        botEntries.add(row(o));
      }
    }
    return Scaffold(
      appBar: AppBar(title: Text(archived ? l.discArchived : l.discTitle)),
      body: SideSafe(
        child: Column(
          children: [
            if (error != null)
              NoticeBar(
                friendlyError(error!, l),
                onClose: () => setState(() => error = null),
              ),
            Expanded(
              child: !loaded
                  ? const Center(child: HexSpinner(size: Ic.hero))
                  : RefreshIndicator(
                      onRefresh: () {
                        seq = 0;
                        return load();
                      },
                      child: CustomScrollView(
                        // 内容不满一屏也能下拉刷新
                        physics: const AlwaysScrollableScrollPhysics(),
                        slivers: [
                          const SliverToBoxAdapter(child: SizedBox(height: 8)),
                          if (botMode ? botEntries.isEmpty : legacyRows.isEmpty)
                            SliverToBoxAdapter(
                              child: EmptyState(
                                icon: Reicons.bot,
                                text: l.discEmpty,
                              ),
                            )
                          else if (botMode)
                            SliverSection(
                              itemCount: botEntries.length,
                              itemBuilder: (_, i) => botEntries[i],
                            )
                          else
                            SliverSection(
                              itemCount: legacyRows.length,
                              itemBuilder: (_, i) => row(legacyRows[i]),
                            ),
                        ],
                      ),
                    ),
            ),
          ],
        ),
      ),
    );
  }
}
