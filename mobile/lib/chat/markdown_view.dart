import 'dart:async';

import 'package:flutter/gestures.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:markdown/markdown.dart' as md;

import '../l10n/l10n.dart';
import '../ui/file_icons.dart';
import '../ui/highlight.dart';
import '../ui/mermaid.dart';
import '../ui/theme.dart';
import '../ui/reicon.dart';
import 'task_jump.dart';

class MarkdownView extends StatefulWidget {
  const MarkdownView(
    this.data, {
    super.key,
    this.style,
    this.copyActions = false,
    this.onTapTaskId,
  });

  final String data;
  final TextStyle? style;
  final bool copyActions;

  /// 正文或行内代码中的独立词边界任务号 `k_[0-9a-f]{8}` 点击回调。
  final ValueChanged<String>? onTapTaskId;

  @override
  State<MarkdownView> createState() => _MarkdownViewState();
}

class _MarkdownViewState extends State<MarkdownView> {
  late var _nodes = _parse(widget.data);
  final _links = <md.Element, LongPressGestureRecognizer>{};

  @override
  void didUpdateWidget(MarkdownView oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.data != widget.data) {
      _disposeLinks();
      _nodes = _parse(widget.data);
    }
  }

  @override
  void dispose() {
    _disposeLinks();
    super.dispose();
  }

  void _disposeLinks() {
    for (final link in _links.values) {
      link.dispose();
    }
    _links.clear();
  }

  LongPressGestureRecognizer? _linkGesture(md.Element node) {
    final address = node.attributes['href'];
    if (address == null || address.isEmpty) return null;
    return _links.putIfAbsent(
      node,
      () =>
          LongPressGestureRecognizer()
            ..onLongPress = () =>
                unawaited(_copyMarkdownText(context, address)),
    );
  }

  @override
  Widget build(BuildContext context) {
    final base = widget.style ?? DefaultTextStyle.of(context).style;
    if (_nodes.isEmpty) return Text(widget.data, style: base);
    final links = widget.copyActions ? _linkGesture : null;
    final onTapTaskId = widget.onTapTaskId;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        for (final node in _nodes)
          _block(context, node, base, links, onTapTaskId),
      ],
    );
  }
}

/// GitHub 风格，但网址自动识别换成 [_Autolink]。对话页和文件预览共用。
final markdownExtensions = md.ExtensionSet(
  md.ExtensionSet.gitHubFlavored.blockSyntaxes,
  [
    for (final s in md.ExtensionSet.gitHubFlavored.inlineSyntaxes)
      if (s is! md.AutolinkExtensionSyntax) s,
    _Autolink(),
  ],
);

/// markdown 7.3.1 的网址自动识别允许网址里带 `]`，`[打开 https://a.com](https://a.com)` 会把
/// `https://a.com](https://a.com)` 整段吞成一个网址，外面的链接就坏了。只把 `]` 排除在网址外，其余同原版。
class _Autolink extends md.AutolinkExtensionSyntax {
  static final _pattern = RegExp(
    r'((?:(?:https?|ftp):\/\/|www\.)(?:[-_a-z0-9]+\.)*(?:[-a-z0-9]+\.[-a-z0-9]+)'
    r'[^\s<\]]*[^\s<?!.,:*_~\]])'
    r'|([-_.+a-z0-9]+@(?:[-_a-z0-9]+\.)+[-_a-z0-9]*[a-z0-9])',
    multiLine: true,
    caseSensitive: false,
  );

  @override
  RegExp get pattern => _pattern;
}

/// 对话页每秒都会重建（标签状态、状态行），同一段回复不必每次重新解析。
final _parsed = <String, List<md.Node>>{};

List<md.Node> _parse(String data) {
  final hit = _parsed.remove(data);
  if (hit != null) return _parsed[data] = hit;
  // 默认会把 < " & 编码成 HTML 实体；这里直接画文字，不经过 HTML
  final nodes = md.Document(
    extensionSet: markdownExtensions,
    encodeHtml: false,
  ).parse(data);
  if (_parsed.length >= 200) _parsed.remove(_parsed.keys.first);
  return _parsed[data] = nodes;
}

typedef _LinkGesture = LongPressGestureRecognizer? Function(md.Element);

Widget _block(
  BuildContext context,
  md.Node node,
  TextStyle base,
  _LinkGesture? links,
  ValueChanged<String>? onTapTaskId,
) {
  if (node is md.Element) {
    switch (node.tag) {
      case 'p':
        return Padding(
          padding: const EdgeInsets.only(bottom: 6),
          child: Text.rich(
            TextSpan(
              children: _inline(
                context,
                node,
                base,
                links,
                onTapTaskId: onTapTaskId,
              ),
            ),
          ),
        );
      case 'pre':
        return markdownCodeBlock(
          context,
          node,
          base,
          copySource: links != null,
        );
      case 'ul':
      case 'ol':
        final ordered = node.tag == 'ol';
        var index = 1;
        return Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            for (final child in node.children ?? const <md.Node>[])
              if (child is md.Element && child.tag == 'li')
                Padding(
                  padding: const EdgeInsets.only(bottom: 2),
                  child: Text.rich(
                    TextSpan(
                      children: [
                        TextSpan(
                          text: ordered ? '${index++}. ' : '• ',
                          style: base.copyWith(color: _muted(context)),
                        ),
                        ..._inline(
                          context,
                          child,
                          base,
                          links,
                          onTapTaskId: onTapTaskId,
                        ),
                      ],
                    ),
                  ),
                ),
          ],
        );
      case 'blockquote':
        return Container(
          margin: const EdgeInsets.only(bottom: 6),
          padding: const EdgeInsets.only(left: 10),
          decoration: BoxDecoration(
            border: Border(left: BorderSide(color: _line(context), width: 3)),
          ),
          child: Text.rich(
            TextSpan(
              style: base.copyWith(color: _muted(context)),
              children: _inline(
                context,
                node,
                base.copyWith(color: _muted(context)),
                links,
                onTapTaskId: onTapTaskId,
              ),
            ),
          ),
        );
      case 'h1':
      case 'h2':
      case 'h3':
        final size = switch (node.tag) {
          'h1' => Fs.heading,
          'h2' => Fs.title,
          _ => Fs.body,
        };
        // 行内的每段都带自己的样式，标题样式要当 base 传进去，只设在外层会被盖掉
        final heading = base.copyWith(
          fontWeight: Fw.bold,
          fontSize: size,
          height: Lh.title,
        );
        return Padding(
          padding: const EdgeInsets.only(top: 4, bottom: 6),
          child: Text.rich(
            TextSpan(
              style: heading,
              children: _inline(
                context,
                node,
                heading,
                links,
                onTapTaskId: onTapTaskId,
              ),
            ),
          ),
        );
      case 'table':
        return _tableBlock(context, node, base, links, onTapTaskId);
      default:
        return Text.rich(
          TextSpan(
            children: _inline(
              context,
              node,
              base,
              links,
              onTapTaskId: onTapTaskId,
            ),
          ),
        );
    }
  }
  return Text(node.textContent, style: base);
}

/// GFM 表格横向可滚渲染，各单元格独立解析内联节点与 `k_[0-9a-f]{8}` 芯片，避免单元格文本粘连或误判边界。
Widget _tableBlock(
  BuildContext context,
  md.Element tableNode,
  TextStyle base,
  _LinkGesture? links,
  ValueChanged<String>? onTapTaskId,
) {
  final c = PosseColors.of(context);
  final headerRows = <List<md.Element>>[];
  final bodyRows = <List<md.Element>>[];

  void collectRows(md.Element container, List<List<md.Element>> target) {
    for (final child in container.children ?? const <md.Node>[]) {
      if (child is! md.Element || child.tag != 'tr') continue;
      final cells = <md.Element>[
        for (final cell in child.children ?? const <md.Node>[])
          if (cell is md.Element && (cell.tag == 'th' || cell.tag == 'td'))
            cell,
      ];
      if (cells.isNotEmpty) target.add(cells);
    }
  }

  for (final section in tableNode.children ?? const <md.Node>[]) {
    if (section is! md.Element) continue;
    if (section.tag == 'thead') {
      collectRows(section, headerRows);
    } else if (section.tag == 'tbody') {
      collectRows(section, bodyRows);
    } else if (section.tag == 'tr') {
      collectRows(tableNode, bodyRows);
      break;
    }
  }
  final allRows = [...headerRows, ...bodyRows];
  if (allRows.isEmpty) {
    return Text(tableNode.textContent, style: base);
  }
  var colCount = 0;
  for (final r in allRows) {
    if (r.length > colCount) colCount = r.length;
  }
  if (colCount == 0) {
    return Text(tableNode.textContent, style: base);
  }

  TableRow buildRow(List<md.Element> cells, {required bool header}) {
    final cellStyle = header
        ? base.copyWith(fontSize: Fs.small, fontWeight: Fw.medium, color: c.muted)
        : base.copyWith(fontSize: Fs.small, color: base.color ?? c.text);
    return TableRow(
      decoration: header ? BoxDecoration(color: c.tableHead) : null,
      children: [
        for (var i = 0; i < colCount; i++)
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 6),
            child: i < cells.length
                ? Text.rich(
                    TextSpan(
                      children: _inline(
                        context,
                        cells[i],
                        cellStyle,
                        links,
                        onTapTaskId: onTapTaskId,
                        prevText: '',
                        nextText: '',
                      ),
                    ),
                  )
                : const SizedBox.shrink(),
          ),
      ],
    );
  }

  return Padding(
    padding: const EdgeInsets.only(top: 4, bottom: 8),
    child: Container(
      decoration: BoxDecoration(
        border: Border.all(color: c.line),
        borderRadius: BorderRadius.circular(Rd.small),
      ),
      clipBehavior: Clip.antiAlias,
      child: SingleChildScrollView(
        scrollDirection: Axis.horizontal,
        child: Table(
          defaultColumnWidth: const IntrinsicColumnWidth(),
          border: TableBorder.symmetric(
            inside: BorderSide(color: c.line),
          ),
          children: [
            for (final r in headerRows) buildRow(r, header: true),
            for (final r in bodyRows) buildRow(r, header: false),
          ],
        ),
      ),
    ),
  );
}

/// 将纯文本中的独立词边界 `k_[0-9a-f]{8}` 转为可点击任务芯片，供 MarkdownView 与飞书卡片表格单元格共用。
List<InlineSpan> buildTaskChipSpans(
  BuildContext context,
  String text,
  TextStyle style,
  ValueChanged<String>? onTapTaskId, {
  GestureRecognizer? gesture,
  bool inLink = false,
  String prevText = '',
  String nextText = '',
}) {
  return _textWithTaskChips(
    context,
    text,
    style,
    gesture,
    onTapTaskId,
    inLink: inLink,
    prevText: prevText,
    nextText: nextText,
  );
}

/// 提取 Markdown 显式链接里的本地文件路径（用于展示文件类型图标），网页或锚点链接返回空。
String? _fileLinkPath(String? href) {
  if (href == null) return null;
  final raw = href.trim();
  if (raw.isEmpty || raw.startsWith('#')) return null;
  final lower = raw.toLowerCase();
  if (lower.startsWith('http://') ||
      lower.startsWith('https://') ||
      lower.startsWith('mailto:') ||
      lower.startsWith('tel:') ||
      lower.startsWith('javascript:') ||
      lower.startsWith('data:')) {
    return null;
  }
  var path = raw;
  if (lower.startsWith('file://')) {
    final u = Uri.tryParse(raw);
    if (u == null || u.path.isEmpty) return null;
    path = u.path;
  } else {
    if (raw.contains('://')) return null;
    final hash = path.indexOf('#');
    if (hash >= 0) path = path.substring(0, hash);
    final query = path.indexOf('?');
    if (query >= 0) path = path.substring(0, query);
  }
  path = path.replaceFirst(RegExp(r':\d+(?::\d+)?$'), '').trim();
  return path.isEmpty ? null : path;
}

List<InlineSpan> _textWithTaskChips(
  BuildContext context,
  String text,
  TextStyle style,
  GestureRecognizer? gesture,
  ValueChanged<String>? onTapTaskId, {
  bool inLink = false,
  String prevText = '',
  String nextText = '',
}) {
  if (onTapTaskId == null || inLink || !text.contains('k_')) {
    return [TextSpan(text: text, style: style, recognizer: gesture)];
  }
  final matches = findTaskIdMatches(
    text,
    prevText: prevText,
    nextText: nextText,
  );
  if (matches.isEmpty) {
    return [TextSpan(text: text, style: style, recognizer: gesture)];
  }
  final c = PosseColors.of(context);
  final spans = <InlineSpan>[];
  var cursor = 0;
  for (final m in matches) {
    if (m.start > cursor) {
      spans.add(
        TextSpan(
          text: text.substring(cursor, m.start),
          style: style,
          recognizer: gesture,
        ),
      );
    }
    spans.add(
      WidgetSpan(
        alignment: PlaceholderAlignment.middle,
        child: SelectionContainer.disabled(
          child: GestureDetector(
            key: Key('task-chip-${m.id}'),
            onTap: () => onTapTaskId(m.id),
            child: Container(
              padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
              decoration: BoxDecoration(
                color: c.inlineFileBg,
                borderRadius: BorderRadius.circular(Rd.small),
              ),
              child: Text(
                m.id,
                style: mono(Fs.small, color: c.sky),
              ),
            ),
          ),
        ),
      ),
    );
    cursor = m.end;
  }
  if (cursor < text.length) {
    spans.add(
      TextSpan(
        text: text.substring(cursor),
        style: style,
        recognizer: gesture,
      ),
    );
  }
  return spans;
}

List<InlineSpan> _inline(
  BuildContext context,
  md.Node node,
  TextStyle base,
  _LinkGesture? links, {
  GestureRecognizer? gesture,
  bool inFileLink = false,
  bool inLink = false,
  ValueChanged<String>? onTapTaskId,
  String prevText = '',
  String nextText = '',
}) {
  if (node is md.Text) {
    return _textWithTaskChips(
      context,
      node.text,
      base,
      gesture,
      onTapTaskId,
      inLink: inLink,
      prevText: prevText,
      nextText: nextText,
    );
  }
  if (node is! md.Element) {
    return _textWithTaskChips(
      context,
      node.textContent,
      base,
      gesture,
      onTapTaskId,
      inLink: inLink,
      prevText: prevText,
      nextText: nextText,
    );
  }
  if (node.tag == 'pre' && links != null) {
    return [
      WidgetSpan(
        child: markdownCodeBlock(context, node, base, copySource: true),
      ),
    ];
  }
  final c = PosseColors.of(context);
  String? filePath;
  if (node.tag == 'a') {
    filePath = _fileLinkPath(node.attributes['href']);
    gesture = links?.call(node);
  }
  final childInLink = inLink || node.tag == 'a';
  final style = switch (node.tag) {
    'strong' => base.copyWith(fontWeight: Fw.bold),
    'em' => base.copyWith(fontStyle: FontStyle.italic),
    'code' => inFileLink
        ? base
        : base.copyWith(
            fontFamily: monoFamily,
            fontFamilyFallback: monoFallback,
            fontSize: Fs.small,
            color: c.inlineCodeFg,
            backgroundColor: c.inlineCodeBg,
          ),
    'a' => filePath != null
        ? base.copyWith(
            fontFamily: monoFamily,
            fontFamilyFallback: monoFallback,
            fontSize: Fs.small,
            color: c.sky,
          )
        : base.copyWith(
            color: c.accent,
            decoration: TextDecoration.underline,
            decorationColor: c.accent.withValues(alpha: 0.4),
          ),
    _ => base,
  };
  final children = node.children;
  final List<InlineSpan> inner;
  if (node.tag == 'code' || children == null || children.isEmpty) {
    // 反引号本身即词边界分隔符，行内代码不得透传外层邻接英文字符导致误排除（如 任务ID`k_1234abcd`）。
    final isolated = node.tag == 'code';
    inner = _textWithTaskChips(
      context,
      node.textContent,
      style,
      gesture,
      onTapTaskId,
      inLink: childInLink,
      prevText: isolated ? '' : prevText,
      nextText: isolated ? '' : nextText,
    );
  } else {
    inner = <InlineSpan>[
      for (var i = 0; i < children.length; i++)
        ..._inline(
          context,
          children[i],
          style,
          links,
          gesture: gesture,
          inFileLink: inFileLink || filePath != null,
          inLink: childInLink,
          onTapTaskId: onTapTaskId,
          prevText: i > 0 ? children[i - 1].textContent : prevText,
          nextText: i + 1 < children.length
              ? children[i + 1].textContent
              : nextText,
        ),
    ];
  }
  if (filePath != null) {
    return [
      WidgetSpan(
        alignment: PlaceholderAlignment.middle,
        child: SelectionContainer.disabled(
          child: Padding(
            padding: const EdgeInsets.only(right: 4),
            child: FileIconView(filePath, size: Ic.inline),
          ),
        ),
      ),
      ...inner,
    ];
  }
  return inner;
}

Future<void> _copyMarkdownText(BuildContext context, String text) async {
  await Clipboard.setData(ClipboardData(text: text));
  if (!context.mounted) return;
  ScaffoldMessenger.maybeOf(context)
    ?..hideCurrentSnackBar()
    ..showSnackBar(SnackBar(content: Text(context.l10n.commonCopied)));
}

/// 围栏代码块：顶上一行语言名，代码不折行、横向滚动，认得出语言时着色。文件预览也用它。
/// 语言是 mermaid 的画成图（[MermaidBlock]），语言栏右边可以切回源码。
Widget markdownCodeBlock(
  BuildContext context,
  md.Element node,
  TextStyle base, {
  bool copySource = false,
}) {
  var lang = '';
  for (final child in node.children ?? const <md.Node>[]) {
    if (child is! md.Element || child.tag != 'code') continue;
    final cls = child.attributes['class'] ?? '';
    const prefix = 'language-';
    if (cls.startsWith(prefix)) lang = cls.substring(prefix.length);
  }
  final raw = node.textContent;
  final code = raw.trimRight();
  final source = _codeBody(code, lang, base);
  final copy = copySource && raw.isNotEmpty
      ? IconButton(
          tooltip: context.l10n.chatCopyCode,
          icon: const ReiconView(Reicons.copy, size: Ic.small),
          visualDensity: VisualDensity.compact,
          onPressed: () => unawaited(_copyMarkdownText(context, raw)),
        )
      : null;
  if (lang.toLowerCase() == 'mermaid') {
    return MermaidBlock(
      code: code,
      source: source,
      card: (trailing, body) =>
          _codeCard(context, lang, [?trailing, ?copy], body),
    );
  }
  return _codeCard(context, lang, [?copy], source);
}

Widget _codeCard(
  BuildContext context,
  String lang,
  List<Widget> actions,
  Widget body,
) {
  return Container(
    width: double.infinity,
    margin: const EdgeInsets.only(top: 2, bottom: 10),
    decoration: BoxDecoration(
      color: _codeBg(context),
      borderRadius: BorderRadius.circular(Rd.code),
    ),
    clipBehavior: Clip.antiAlias,
    child: Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Container(
          padding: const EdgeInsets.fromLTRB(12, 6, 12, 6),
          decoration: BoxDecoration(
            border: Border(bottom: BorderSide(color: _line(context))),
          ),
          child: Row(
            children: [
              Expanded(
                child: Text(
                  lang.isEmpty ? context.l10n.chatCode : lang,
                  style: mono(Fs.small, color: _muted(context)),
                ),
              ),
              ...actions,
            ],
          ),
        ),
        body,
      ],
    ),
  );
}

// 代码不折行，横向滚动，缩进才对得齐
Widget _codeBody(String code, String lang, TextStyle base) =>
    SingleChildScrollView(
      scrollDirection: Axis.horizontal,
      padding: const EdgeInsets.fromLTRB(12, 10, 12, 12),
      child: Highlighted(
        code: code,
        language: languageForFence(lang),
        builder: (context, hl) {
          final style = mono(Fs.small, height: Lh.read, color: base.color);
          return hl == null
              ? Text(code, softWrap: false, style: style)
              : Text.rich(
                  codeSpan(hl, PosseColors.of(context)),
                  softWrap: false,
                  style: style,
                );
        },
      ),
    );

Color _muted(BuildContext context) => PosseColors.of(context).muted;

Color _codeBg(BuildContext context) => PosseColors.of(context).code;

Color _line(BuildContext context) => PosseColors.of(context).line;
