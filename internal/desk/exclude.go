package desk

import "slices"

// MaxExcludeWindows 限制整屏采集同时排除的窗口 ID 数量上限，兼顾多屏场景与控制帧/进程参数安全。
const MaxExcludeWindows = 64

// NormalizeWindowIDs 过滤 0 并按升序去重，空切片返回 nil，便于比较排除集合是否变化。
func NormalizeWindowIDs(ids []uint32) []uint32 {
	if len(ids) == 0 {
		return nil
	}
	out := make([]uint32, 0, len(ids))
	for _, id := range ids {
		if id != 0 {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// pickExcluded 按 bundle id 从正在运行的应用里挑出要排除的下标。
// want 里没出现的 id 放进 missing，同一个 id 写了多次只报一次。
func pickExcluded(ids, want []string) (hit []int, missing []string) {
	wantSet := make(map[string]struct{}, len(want))
	for _, id := range want {
		if id != "" {
			wantSet[id] = struct{}{}
		}
	}
	seen := make(map[string]struct{}, len(wantSet))
	for i, id := range ids {
		if _, ok := wantSet[id]; !ok {
			continue
		}
		hit = append(hit, i)
		seen[id] = struct{}{}
	}
	reported := make(map[string]struct{}, len(want))
	for _, id := range want {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		if _, ok := reported[id]; ok {
			continue
		}
		reported[id] = struct{}{}
		missing = append(missing, id)
	}
	return hit, missing
}

// pickExcludedWindows 按窗口 ID 和所属应用 bundle id 从 SCShareableContent.windows 里挑出要排除的窗口下标。
// 同时存在 --exclude-app 与屏保遮罩窗 ID 时，用 initWithDisplay:excludingWindows: 统一排除。
func pickExcludedWindows(windowIDs []uint32, bundles []string, wantWindows []uint32, wantApps []string) (hit []int, missingApps []string) {
	winSet := make(map[uint32]struct{}, len(wantWindows))
	for _, id := range wantWindows {
		if id != 0 {
			winSet[id] = struct{}{}
		}
	}
	appSet := make(map[string]struct{}, len(wantApps))
	for _, id := range wantApps {
		if id != "" {
			appSet[id] = struct{}{}
		}
	}
	seenApps := make(map[string]struct{}, len(appSet))
	for i, wid := range windowIDs {
		matched := false
		if _, ok := winSet[wid]; ok {
			matched = true
		}
		if i < len(bundles) && bundles[i] != "" {
			if _, ok := appSet[bundles[i]]; ok {
				matched = true
				seenApps[bundles[i]] = struct{}{}
			}
		}
		if matched {
			hit = append(hit, i)
		}
	}
	reported := make(map[string]struct{}, len(wantApps))
	for _, id := range wantApps {
		if id == "" {
			continue
		}
		if _, ok := seenApps[id]; ok {
			continue
		}
		if _, ok := reported[id]; ok {
			continue
		}
		reported[id] = struct{}{}
		missingApps = append(missingApps, id)
	}
	return hit, missingApps
}
