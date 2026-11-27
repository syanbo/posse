import 'package:flutter_test/flutter_test.dart';
import 'package:posse_mobile/ui/reicon.dart';

extension ReiconFinder on CommonFinders {
  Finder byReicon(ReiconData icon) => byWidgetPredicate(
    (widget) => widget is ReiconView && widget.icon == icon,
    description: 'ReiconView(${icon.name})',
  );

  Finder widgetWithReicon(Type widgetType, ReiconData icon) =>
      ancestor(of: byReicon(icon), matching: byType(widgetType));
}
