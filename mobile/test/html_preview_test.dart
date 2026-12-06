import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/app_state.dart';
import 'package:posse_mobile/files/files.dart';
import 'package:posse_mobile/files/html_preview.dart';
import 'package:posse_mobile/protocol/rpc.dart';
import 'package:webview_flutter_platform_interface/webview_flutter_platform_interface.dart';

class _FakeWebViewPlatform extends WebViewPlatform {
  final loaded = <(String html, String? baseUrl)>[];
  final controllers = <_FakeController>[];

  @override
  PlatformWebViewController createPlatformWebViewController(
    PlatformWebViewControllerCreationParams params,
  ) {
    final c = _FakeController(params, this);
    controllers.add(c);
    return c;
  }

  @override
  PlatformWebViewWidget createPlatformWebViewWidget(
    PlatformWebViewWidgetCreationParams params,
  ) => _FakeWebViewWidget(params);

  @override
  PlatformNavigationDelegate createPlatformNavigationDelegate(
    PlatformNavigationDelegateCreationParams params,
  ) => _FakeNavigationDelegate(params);
}

class _FakeController extends PlatformWebViewController {
  _FakeController(super.params, this.platform) : super.implementation();

  final _FakeWebViewPlatform platform;
  _FakeNavigationDelegate? delegate;
  JavaScriptMode? jsMode;
  Color? bgColor;

  @override
  Future<void> setJavaScriptMode(JavaScriptMode javaScriptMode) async {
    jsMode = javaScriptMode;
  }

  @override
  Future<void> setBackgroundColor(Color color) async {
    bgColor = color;
  }

  @override
  Future<void> setPlatformNavigationDelegate(
    PlatformNavigationDelegate handler,
  ) async {
    delegate = handler as _FakeNavigationDelegate;
  }

  @override
  Future<void> loadHtmlString(String html, {String? baseUrl}) async {
    platform.loaded.add((html, baseUrl));
    delegate?.onPageFinished?.call(baseUrl ?? 'about:blank');
  }
}

class _FakeNavigationDelegate extends PlatformNavigationDelegate {
  _FakeNavigationDelegate(super.params) : super.implementation();

  PageEventCallback? onPageFinished;
  NavigationRequestCallback? onNavigationRequest;

  @override
  Future<void> setOnPageFinished(PageEventCallback onPageFinished) async {
    this.onPageFinished = onPageFinished;
  }

  @override
  Future<void> setOnNavigationRequest(
    NavigationRequestCallback onNavigationRequest,
  ) async {
    this.onNavigationRequest = onNavigationRequest;
  }
}

class _FakeWebViewWidget extends PlatformWebViewWidget {
  _FakeWebViewWidget(super.params) : super.implementation();

  @override
  Widget build(BuildContext context) =>
      const SizedBox.expand(key: Key('fake-webview'));
}

class _HtmlRpc implements PhoneRpc {
  _HtmlRpc(this.html);
  final String html;

  @override
  Future<Map<String, Object?>> call(
    String method,
    Map<String, Object?> params, {
    Duration? timeout,
  }) async {
    if (method == 'files.read') {
      return {'content': html, 'truncated': false};
    }
    return {};
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => null;
}

class _HtmlModel extends PosseAppModel {
  _HtmlModel(this._rpc)
    : super(store: MemoryPairingStore(), settingsStore: MemorySettingsStore());

  final PhoneRpc _rpc;

  @override
  PhoneRpc? get rpc => _rpc;
}

void main() {
  test('isInternalNavigation distinguishes preview base, anchors, and external URLs', () {
    expect(HtmlPreviewView.isInternalNavigation('about:blank'), isTrue);
    expect(
      HtmlPreviewView.isInternalNavigation(HtmlPreviewView.previewBaseUrl),
      isTrue,
    );
    expect(
      HtmlPreviewView.isInternalNavigation(
        '${HtmlPreviewView.previewBaseUrl}#section-1',
      ),
      isTrue,
    );
    expect(HtmlPreviewView.isInternalNavigation('data:text/html,hi'), isTrue);
    expect(HtmlPreviewView.isInternalNavigation('https://example.com'), isFalse);
    expect(HtmlPreviewView.isInternalNavigation('http://example.com'), isFalse);
    expect(HtmlPreviewView.isInternalNavigation('mailto:a@b.com'), isFalse);
  });

  testWidgets('FileViewer opens .html in preview mode by default and toggles to source', (
    tester,
  ) async {
    final prev = WebViewPlatform.instance;
    final fake = _FakeWebViewPlatform();
    WebViewPlatform.instance = fake;
    if (prev != null) addTearDown(() => WebViewPlatform.instance = prev);

    const sample = '<!DOCTYPE html><html><body><h1>Posse Map</h1></body></html>';
    final model = _HtmlModel(_HtmlRpc(sample));
    addTearDown(model.dispose);

    await tester.pumpWidget(
      MaterialApp(
        home: FileViewer(
          model: model,
          worktree: 'w',
          path: 'local-html/posse-concepts-map.html',
        ),
      ),
    );
    await tester.pumpAndSettle();

    // 默认进入预览模式，顶栏显示「源码」切换按钮，WebView 以虚拟 HTTPS 基址加载完整 HTML
    expect(find.byType(HtmlPreviewView), findsOneWidget);
    expect(find.byKey(const Key('fake-webview')), findsOneWidget);
    expect(find.text('源码'), findsOneWidget);
    expect(fake.loaded, [(sample, HtmlPreviewView.previewBaseUrl)]);
    expect(fake.controllers.single.jsMode, JavaScriptMode.unrestricted);

    // 切到源码模式
    await tester.tap(find.text('源码'));
    await tester.pumpAndSettle();
    expect(find.byType(HtmlPreviewView), findsNothing);
    expect(find.text('预览'), findsOneWidget);
    expect(find.textContaining('<!DOCTYPE html>'), findsOneWidget);

    // 切回预览模式
    await tester.tap(find.text('预览'));
    await tester.pumpAndSettle();
    expect(find.byType(HtmlPreviewView), findsOneWidget);
    expect(find.text('源码'), findsOneWidget);
  });
}
