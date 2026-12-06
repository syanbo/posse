/// 终端里点到的链接在手机上怎么打开。纯计算，不碰终端控件。
sealed class LinkTarget {
  const LinkTarget();
}

/// 交给系统浏览器或邮件。
class OpenUrl extends LinkTarget {
  const OpenUrl(this.uri);

  final Uri uri;
}

/// 文件或目录路径：工作区内为相对路径，工作区外为电脑绝对路径（含 `~`）。
class OpenFile extends LinkTarget {
  const OpenFile(this.path);

  final String path;
}

/// 无法解析到本地路径的链接（如未知的 `~user` 缩写）。
class NotInWorkspace extends LinkTarget {
  const NotInWorkspace(this.path);

  final String path;
}

const _webSchemes = {'http', 'https', 'mailto'};

/// [root] 是工作区在电脑上的路径，不知道时为 null。
/// 文件链接优先用 flterm 按终端当前目录解析出的绝对路径，没有时相对路径按工作区根目录算。
LinkTarget? resolveLink({
  Uri? uri,
  String? filePath,
  String? resolvedPath,
  String? root,
}) {
  if (uri != null) {
    final scheme = uri.scheme.toLowerCase();
    if (_webSchemes.contains(scheme)) return OpenUrl(uri);
    if (scheme != 'file') return null;
    return _file(Uri.decodeComponent(uri.path), root);
  }
  final path = resolvedPath ?? filePath;
  if (path == null || path.isEmpty) return null;
  return _file(path, root);
}

LinkTarget? _file(String path, String? root) {
  if (path == '~') return const OpenFile('~');
  if (path.startsWith('~/')) {
    final sub = _normalize(path.substring(2));
    if (sub == null) return null;
    return OpenFile(sub.isEmpty ? '~' : '~/$sub');
  }
  if (path.startsWith('~')) return NotInWorkspace(path);
  if (!path.startsWith('/')) {
    final rel = _normalize(path);
    if (rel != null) return rel.isEmpty ? null : OpenFile(rel);
    if (root == null || root.isEmpty) return null;
    final cleanRoot = root.endsWith('/') ? root : '$root/';
    return _file('$cleanRoot$path', root);
  }
  final abs = _normalize(path.substring(1));
  if (abs == null) return null;
  final base = root == null ? null : _normalize(root.replaceFirst('/', ''));
  if (base != null && base.isNotEmpty) {
    for (final candidate in _aliases(base)) {
      if (abs == candidate) return OpenFile('/$abs');
      if (abs.startsWith('$candidate/')) {
        return OpenFile(abs.substring(candidate.length + 1));
      }
    }
  }
  return OpenFile(abs.isEmpty ? '/' : '/$abs');
}

/// macOS 上 /var、/tmp 是 /private 下的符号链接，终端报的目录常带着 /private。
List<String> _aliases(String base) {
  if (base.startsWith('private/')) return [base, base.substring(8)];
  if (base.startsWith('var/') || base.startsWith('tmp/')) {
    return [base, 'private/$base'];
  }
  return [base];
}

/// 去掉 `.`、空段，`..` 往上退；退出根目录时返回 null。结果不带开头的 `/`。
String? _normalize(String path) {
  final out = <String>[];
  for (final part in path.split('/')) {
    if (part.isEmpty || part == '.') continue;
    if (part == '..') {
      if (out.isEmpty) return null;
      out.removeLast();
      continue;
    }
    out.add(part);
  }
  return out.join('/');
}
