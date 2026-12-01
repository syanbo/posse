package androiddevice

import (
	"context"
	"slices"
	"strings"
)

type App struct {
	Label, Package, Activity string
	System                   bool
}

func (d Device) Apps(ctx context.Context) ([]App, error) {
	activities, err := d.activities(ctx)
	if err != nil {
		return nil, err
	}
	var labels map[string]App
	if l, ok := d.Bridge.(interface {
		LauncherList(context.Context, string) (string, error)
	}); ok {
		raw, err := l.LauncherList(ctx, d.Serial)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil {
			labels = appLabels(raw)
		}
	}
	seen := map[string]bool{}
	var apps []App
	for _, activity := range activities {
		pkg, _, _ := strings.Cut(activity, "/")
		if seen[pkg] {
			continue
		}
		seen[pkg] = true
		app := labels[pkg]
		app.Package, app.Activity = pkg, activity
		if app.Label == "" {
			app.Label = pkg
		}
		apps = append(apps, app)
	}
	slices.SortFunc(apps, func(a, b App) int {
		if r := strings.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label)); r != 0 {
			return r
		}
		return strings.Compare(a.Package, b.Package)
	})
	return apps, nil
}

// scrcpy 的名称栏过长时把包名挪到下一行。包名须再与当前用户可启动的 Activity 对照。
func appLabels(raw string) map[string]App {
	labels := map[string]App{}
	_, raw, ok := strings.Cut(raw, "List of apps:")
	if !ok {
		return labels
	}
	lines := strings.Split(raw, "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], "\r")
		if !strings.HasPrefix(line, " * ") && !strings.HasPrefix(line, " - ") {
			continue
		}
		system := line[1] == '*'
		body := strings.TrimSpace(line[3:])
		var name, pkg string
		if i+1 < len(lines) && strings.HasPrefix(lines[i+1], "    ") {
			name = body
			i++
			pkg = strings.TrimSpace(lines[i])
		} else {
			at := strings.LastIndexByte(body, ' ')
			if at < 0 {
				continue
			}
			name, pkg = strings.TrimSpace(body[:at]), body[at+1:]
		}
		if name != "" && component.MatchString(pkg+"/Main") {
			labels[pkg] = App{Label: name, Package: pkg, System: system}
		}
	}
	return labels
}
