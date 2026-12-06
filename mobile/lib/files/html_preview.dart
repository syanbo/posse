import 'dart:async';

import 'package:flutter/material.dart';
import 'package:url_launcher/url_launcher.dart';
import 'package:webview_flutter/webview_flutter.dart';

import '../ui/loading.dart';

/// 手机端本地 HTML 文件预览（使用系统 WebView 渲染完整样式与交互脚本）。
/// 使用虚拟 HTTPS 基址加载，让页面内的 `localStorage` 与 `#anchor` 正常工作且不暴露本机文件路径；
/// 页面内点击外部 http/https/mailto 链接时交给系统浏览器打开，避免把预览页带离原文档。
class HtmlPreviewView extends StatefulWidget {
  const HtmlPreviewView({
    super.key,
    required this.html,
    required this.backgroundColor,
  });

  final String html;
  final Color backgroundColor;

  /// 本地 HTML 预览使用的虚拟基址。
  static const previewBaseUrl = 'https://posse.local/';

  /// 判断 WebView 导航请求是否应留在预览页内，还是交给系统浏览器。
  static bool isInternalNavigation(String url) {
    return url == 'about:blank' ||
        url.startsWith(previewBaseUrl) ||
        url.startsWith('data:') ||
        url.startsWith('blob:');
  }

  @override
  State<HtmlPreviewView> createState() => _HtmlPreviewViewState();
}

class _HtmlPreviewViewState extends State<HtmlPreviewView> {
  late final WebViewController _controller;
  var _loading = true;

  @override
  void initState() {
    super.initState();
    _controller = WebViewController()
      ..setJavaScriptMode(JavaScriptMode.unrestricted)
      ..setBackgroundColor(widget.backgroundColor)
      ..setNavigationDelegate(
        NavigationDelegate(
          onPageFinished: (_) {
            if (mounted && _loading) setState(() => _loading = false);
          },
          onNavigationRequest: _onNavigation,
        ),
      )
      ..loadHtmlString(widget.html, baseUrl: HtmlPreviewView.previewBaseUrl);
  }

  @override
  void didUpdateWidget(HtmlPreviewView oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.backgroundColor != widget.backgroundColor) {
      unawaited(_controller.setBackgroundColor(widget.backgroundColor));
    }
    if (oldWidget.html != widget.html) {
      setState(() => _loading = true);
      unawaited(
        _controller.loadHtmlString(
          widget.html,
          baseUrl: HtmlPreviewView.previewBaseUrl,
        ),
      );
    }
  }

  NavigationDecision _onNavigation(NavigationRequest request) {
    final url = request.url;
    if (!request.isMainFrame || HtmlPreviewView.isInternalNavigation(url)) {
      return NavigationDecision.navigate;
    }
    final uri = Uri.tryParse(url);
    if (uri != null &&
        const {'http', 'https', 'mailto'}.contains(uri.scheme.toLowerCase())) {
      unawaited(launchUrl(uri, mode: LaunchMode.externalApplication));
    }
    return NavigationDecision.prevent;
  }

  @override
  Widget build(BuildContext context) {
    return Stack(
      children: [
        WebViewWidget(controller: _controller),
        if (_loading) const Center(child: PosseLoader()),
      ],
    );
  }
}
