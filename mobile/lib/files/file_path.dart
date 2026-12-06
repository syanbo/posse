/// 是否是工作区外的本机绝对路径（含 `~` 开头路径）。
bool isAbsoluteFilePath(String path) =>
    path.startsWith('/') || path == '~' || path.startsWith('~/');

/// 构造 `files.*` RPC 的路径参数：工作区内传 `relativePath`，工作区外传 `absolutePath`。
Map<String, Object?> fileRpcParams(
  String worktree,
  String path, [
  Map<String, Object?> extra = const {},
]) => {
  if (isAbsoluteFilePath(path)) ...{
    if (worktree.isNotEmpty) 'worktree': worktree,
    'absolutePath': path,
  } else ...{
    'worktree': worktree,
    'relativePath': path,
  },
  ...extra,
};
