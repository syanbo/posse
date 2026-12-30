import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import 'app_state.dart';
import 'background.dart';
import 'desk/desk_page.dart';
import 'desk/pip_overlay.dart';
import 'l10n/l10n.dart';
import 'ui/keyboard.dart';
import 'ui/splash.dart';
import 'ui/theme.dart';
import 'ui/widgets.dart' show setStatusClocksActive;
import 'update/update.dart';
import 'voice/voice_service.dart';
import 'workspace/workspace.dart';

/// 点通知打开会话时从这里拿到导航，见 [PosseAppModel.onOpenSession]。
final _navigator = GlobalKey<NavigatorState>();

void main() {
  WidgetsFlutterBinding.ensureInitialized();
  // 启动即启用边到边模式，使冷启动首页与从远程桌面返回后的状态栏/导航栏表现完全一致。
  unawaited(SystemChrome.setEnabledSystemUIMode(SystemUiMode.edgeToEdge));
  runApp(PosseApp(model: PosseAppModel()));
}

class PosseApp extends StatefulWidget {
  const PosseApp({super.key, required this.model});

  final PosseAppModel model;

  @override
  State<PosseApp> createState() => _PosseAppState();
}

class _PosseAppState extends State<PosseApp> with WidgetsBindingObserver {
  final _keyboard = KeyboardDismisser();
  // 主题只看深浅，建一次：模型每次通知根部都重建，不用每次都重新算两套
  final _light = posseTheme(Brightness.light);
  final _dark = posseTheme(Brightness.dark);
  bool _splash = true;
  // 必须在 initState 立即初始化而非用 late 懒求值：否则首次 notifyListeners() 时
  // 才触发 _captureRootState()，导致 next == _rootState 恒真，跳过 setState 卡死在闪屏页。
  late (String, String, bool, bool) _rootState;

  (String, String, bool, bool) _captureRootState() => (
    widget.model.settings.theme,
    widget.model.settings.language,
    widget.model.restored,
    widget.model.offer == null && widget.model.computers.isEmpty,
  );

  @override
  void initState() {
    super.initState();
    _rootState = _captureRootState();
    WidgetsBinding.instance.addObserver(this);
    unawaited(voicePlatform.cleanupStaleAudio());
    widget.model.addListener(_rebuild);
    widget.model.onOpenSession = (tab) {
      final nav = _navigator.currentState;
      if (nav == null) return;
      nav.popUntil((route) => route.isFirst);
      openSession(nav.context, widget.model, tab);
    };
    widget.model.restore();
    startUpdateChecks();
  }

  var _away = false;

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    // 拉下控制中心、弹权限框只到 inactive，连接没被冻住，不用查
    switch (state) {
      case AppLifecycleState.hidden:
      case AppLifecycleState.paused:
        setStatusClocksActive(false);
        unawaited(widget.model.sessionDrafts.flush());
        if (!_away) widget.model.presence(foreground: false);
        _away = true;
      case AppLifecycleState.resumed:
        setStatusClocksActive(true);
        if (_away) {
          widget.model.presence(foreground: true);
          unawaited(widget.model.wake());
          startUpdateChecks();
          // 系统可单独更改通知或角标权限；连接仍活着时也要重新检查。
          unawaited(widget.model.registerPush());
        }
        _away = false;
      case AppLifecycleState.inactive:
      case AppLifecycleState.detached:
        break;
    }
  }

  @override
  void didHaveMemoryPressure() {
    widget.model.fileCache.clear();
    widget.model.sessionDrafts.evictPreviewBytes();
  }

  @override
  void didUpdateWidget(PosseApp oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (!identical(oldWidget.model, widget.model)) {
      oldWidget.model.removeListener(_rebuild);
      widget.model.addListener(_rebuild);
      _rootState = _captureRootState();
    }
  }

  @override
  void dispose() {
    if (_away) setStatusClocksActive(true);
    WidgetsBinding.instance.removeObserver(this);
    widget.model.removeListener(_rebuild);
    widget.model.dispose();
    super.dispose();
  }

  void _rebuild() {
    syncKeepAlive(widget.model.settings.backgroundKeep);
    final next = _captureRootState();
    if (next == _rootState) return;
    _rootState = next;
    if (mounted) setState(() {});
  }

  @override
  Widget build(BuildContext context) {
    return MaterialApp(
      title: 'Posse',
      debugShowCheckedModeBanner: false,
      scrollBehavior: const PosseScrollBehavior(),
      navigatorKey: _navigator,
      navigatorObservers: [_keyboard],
      locale: chosenLocale(widget.model.settings.language),
      localizationsDelegates: AppLocalizations.localizationsDelegates,
      supportedLocales: AppLocalizations.supportedLocales,
      // 界面语言定下后记下，变了再报给电脑（见 PosseAppModel.localeChanged）。
      // 闪屏盖在首页上面，首页在底下照常建好，淡出后直接露出来。
      // 一直包一层 Stack：闪屏退了换成直接返回 child 的话，Navigator 换了位置会重建
      builder: (context, child) {
        if (setPosseLocale(Localizations.localeOf(context))) {
          WidgetsBinding.instance.addPostFrameCallback(
            (_) => widget.model.localeChanged(),
          );
        }
        final pad = MediaQuery.paddingOf(context);
        final keyboard = MediaQuery.viewInsetsOf(context).bottom;
        return AnnotatedRegion<SystemUiOverlayStyle>(
          value: posseSystemOverlayStyle(Theme.of(context).brightness),
          child: Stack(
            children: [
              child!,
              Positioned.fill(
                key: const ValueKey('app-global-desk-pip'),
                child: DeskPipOverlay(
                  controller: widget.model.deskPip,
                  topSafe: pad.top,
                  leftSafe: pad.left,
                  rightSafe: pad.right,
                  bottomInset: math.max(keyboard, pad.bottom),
                  initialTopInset: 48,
                  initialBottomInset: 64,
                  navigatorKey: _navigator,
                  onExpandFullscreen: () {
                    final nav = _navigator.currentState;
                    if (nav == null) return;
                    unawaited(openDeskFullscreen(nav, widget.model));
                  },
                ),
              ),
              if (_splash)
                PosseSplash(
                  ready: widget.model.restored,
                  onDone: () => setState(() => _splash = false),
                ),
            ],
          ),
        );
      },
      theme: _light,
      darkTheme: _dark,
      // 默认深色，可在设置里换成浅色或跟随系统
      themeMode: switch (widget.model.settings.theme) {
        'light' => ThemeMode.light,
        'system' => ThemeMode.system,
        _ => ThemeMode.dark,
      },
      // 配对过电脑就留在首页，换电脑、重连时不闪回配对页
      home: widget.model.offer == null && widget.model.computers.isEmpty
          ? PairScreen(model: widget.model)
          : WorkspaceScreen(model: widget.model),
    );
  }
}
