import 'dart:math' as math;
import 'dart:ui' show Offset, Rect, Size;

/// 2D PiP 贴边收折停靠方向。
enum DeskPipDockSide { left, right }

/// 2D PiP 小窗最小尺寸（保留顶栏双击标题区、快捷操作与清晰预览）。
const deskPipMinWidth = 204.0;
const deskPipMinHeight = 132.0;

/// 2D PiP 贴边收折判定阈值：小窗超出屏幕左/右边缘超过自身宽度的 32% 时自动吸附收折。
const deskPipEdgeDockRatio = 0.32;

/// 计算终端页 2D PiP 小窗的默认初始位置与尺寸：
/// 放在左上偏内侧，默认避开右侧小幽灵手柄、横屏刘海安全区与底部智能输入栏。
Rect defaultPipRect(
  Size bounds, {
  double topSafe = 44,
  double bottomInset = 72,
  double leftSafe = 0,
  double rightSafe = 0,
  double margin = 10,
}) {
  final availW = math.max(
    deskPipMinWidth,
    bounds.width - leftSafe - rightSafe - margin * 2,
  );
  final availH = math.max(
    deskPipMinHeight,
    bounds.height - topSafe - bottomInset - margin * 2,
  );
  final w = (bounds.width * 0.54)
      .clamp(deskPipMinWidth, math.min(248.0, availW))
      .toDouble();
  final h = (bounds.height * 0.34)
      .clamp(deskPipMinHeight, math.min(280.0, availH))
      .toDouble();
  return clampPipRect(
    Rect.fromLTWH(leftSafe + margin, topSafe + margin, w, h),
    bounds,
    topSafe: topSafe,
    bottomInset: bottomInset,
    leftSafe: leftSafe,
    rightSafe: rightSafe,
    margin: margin,
  );
}

/// 将 2D PiP 矩形收敛在终端可见安全区内（软键盘弹出时自动顶起避让，不遮输入光标行）。
Rect clampPipRect(
  Rect rect,
  Size bounds, {
  double topSafe = 44,
  double bottomInset = 72,
  double leftSafe = 0,
  double rightSafe = 0,
  double margin = 8,
}) {
  final maxW = math.max(
    deskPipMinWidth,
    bounds.width - leftSafe - rightSafe - margin * 2,
  );
  final maxH = math.max(
    deskPipMinHeight,
    bounds.height - topSafe - bottomInset - margin * 2,
  );
  final w = rect.width.clamp(deskPipMinWidth, maxW).toDouble();
  final h = rect.height.clamp(deskPipMinHeight, maxH).toDouble();
  final minX = leftSafe + margin;
  final maxX = math.max(minX, bounds.width - rightSafe - w - margin);
  final minY = topSafe + margin;
  final maxY = math.max(minY, bounds.height - bottomInset - h - margin);
  final x = rect.left.clamp(minX, maxX).toDouble();
  final y = rect.top.clamp(minY, maxY).toDouble();
  return Rect.fromLTWH(x, y, w, h);
}

/// 2D 任意宽高比拖拽缩放（右下角抓手），保持左上角不动并受终端可见安全区约束。
Rect resizePipRect(
  Rect origin,
  Offset delta,
  Size bounds, {
  double topSafe = 44,
  double bottomInset = 72,
  double leftSafe = 0,
  double rightSafe = 0,
  double margin = 8,
}) {
  final maxW = math.max(
    deskPipMinWidth,
    bounds.width - rightSafe - origin.left - margin,
  );
  final maxH = math.max(
    deskPipMinHeight,
    bounds.height - bottomInset - origin.top - margin,
  );
  final w = (origin.width + delta.dx).clamp(deskPipMinWidth, maxW).toDouble();
  final h = (origin.height + delta.dy).clamp(deskPipMinHeight, maxH).toDouble();
  return clampPipRect(
    Rect.fromLTWH(origin.left, origin.top, w, h),
    bounds,
    topSafe: topSafe,
    bottomInset: bottomInset,
    leftSafe: leftSafe,
    rightSafe: rightSafe,
    margin: margin,
  );
}

/// 拖动松手时判断是否应触发贴边收折（超左/右边缘超过 [ratio] 宽度）。
DeskPipDockSide? detectPipEdgeDock(
  Rect draggedRect,
  double boundsWidth, {
  double ratio = deskPipEdgeDockRatio,
}) {
  if (boundsWidth <= 0 || draggedRect.width <= 0) return null;
  if (draggedRect.left + draggedRect.width * ratio < 0) {
    return DeskPipDockSide.left;
  }
  if (draggedRect.right - draggedRect.width * ratio > boundsWidth) {
    return DeskPipDockSide.right;
  }
  return null;
}
