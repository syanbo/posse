package deviceui

import (
	"fmt"
	"image"
	"image/color"
	"strings"
	"testing"
)

const sampleHierarchyXML = `<?xml version="1.0" encoding="UTF-8"?>
<hierarchy rotation="0" active-package="com.demo.app">
  <node index="0" class="android.widget.FrameLayout" package="com.demo.app" bounds="[0,0][1200,2670]" visible-to-user="true" enabled="true">
    <node index="0" class="android.widget.EditText" package="com.demo.app" resource-id="com.demo.app:id/search_input" text="" content-desc="Search" clickable="true" focusable="true" focused="true" enabled="true" visible-to-user="true" bounds="[60,120][1140,260]"/>
    <node index="1" class="android.widget.TextView" package="com.demo.app" resource-id="com.demo.app:id/title" text="WLAN" content-desc="WLAN" clickable="true" enabled="true" visible-to-user="true" bounds="[120,400][400,500]"/>
    <node index="2" class="android.widget.Switch" package="com.demo.app" resource-id="com.demo.app:id/toggle" text="" content-desc="Toggle WLAN" checkable="true" checked="true" clickable="true" enabled="true" visible-to-user="true" bounds="[960,400][1120,500]"/>
    <node index="3" class="android.widget.TextView" package="com.demo.app" text="Hidden" visible-to-user="false" bounds="[0,600][200,700]"/>
  </node>
</hierarchy>`

func TestParseFilterAndFormatText(t *testing.T) {
	obs, err := ParseXML([]byte(sampleHierarchyXML), 1200, 2670, "uiautomation", false)
	if err != nil {
		t.Fatalf("ParseXML failed: %v", err)
	}
	if obs.ForegroundPackage != "com.demo.app" {
		t.Fatalf("unexpected package: %q", obs.ForegroundPackage)
	}
	if len(obs.Nodes) != 3 {
		t.Fatalf("expected 3 meaningful visible nodes, got %d: %+v", len(obs.Nodes), obs.Nodes)
	}
	if obs.Nodes[0].Ref != "e1" || !obs.Nodes[0].HasTrait("editable") {
		t.Fatalf("unexpected first node: %+v", obs.Nodes[0])
	}

	var store SnapshotStore
	store.Save(obs, 77)

	filtered, err := Filter(obs, FilterOptions{})
	if err != nil {
		t.Fatal(err)
	}
	text := FormatText(filtered)
	for _, want := range []string{
		`snapshot=s1 generation=77 screen=1200x2670 package="com.demo.app" source=uiautomation protected=false tag=`,
		`[e1] EditText label="Search" id="search_input" bounds=60,120,1140,260 clickable editable focused`,
		`[e2] TextView text="WLAN" id="title" bounds=120,400,400,500 clickable`,
		`[e3] Switch label="Toggle WLAN" id="toggle" bounds=960,400,1120,500 clickable checkable checked`,
		`nodes: candidates=3 matched=3 shown=3 truncated=false omitted=0`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("formatted text missing %q:\n%s", want, text)
		}
	}
	// label 与 text 相同时必须省略 label
	if strings.Contains(text, `label="WLAN"`) {
		t.Fatalf("expected duplicate label to be omitted:\n%s", text)
	}

	// 查询与数量截断校验
	qRes, err := Filter(obs, FilterOptions{Query: "wlan", HasQuery: true, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if qRes.MatchedCount != 2 || len(qRes.Nodes) != 1 || !qRes.Truncated {
		t.Fatalf("unexpected query filter result: %+v", qRes)
	}
	if qTxt := FormatText(qRes); !strings.Contains(qTxt, "matched=2 shown=1 truncated=true omitted=1") {
		t.Fatalf("expected omitted=1 for limit truncation, got:\n%s", qTxt)
	}
	if _, err := Filter(obs, FilterOptions{Query: "   ", HasQuery: true}); err == nil {
		t.Fatal("expected error on whitespace-only query")
	}
}

func TestFormatTextBudgetTruncation(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<hierarchy active-package="com.demo.app">`)
	for i := 0; i < 230; i++ {
		fmt.Fprintf(&b, `<node class="android.widget.TextView" package="com.demo.app" text="Item %d" bounds="[0,%d][100,%d]" visible-to-user="true"/>`, i, i*10, i*10+8)
	}
	b.WriteString(`</hierarchy>`)
	obs, err := ParseXML([]byte(b.String()), 1080, 2400, "uiautomation", false)
	if err != nil {
		t.Fatal(err)
	}
	f, err := Filter(obs, FilterOptions{})
	if err != nil {
		t.Fatal(err)
	}
	txt := FormatText(f)
	if !strings.Contains(txt, "shown=200 truncated=true omitted=30") {
		t.Fatalf("expected 200-line cap truncation summary, got:\n%s", txt[len(txt)-120:])
	}
}

func TestPhysicalToVideoAndSnapshotStore(t *testing.T) {
	pt, err := PhysicalToVideo(image.Pt(600, 1335), image.Pt(1200, 2670), image.Pt(576, 1280))
	if err != nil {
		t.Fatalf("PhysicalToVideo failed: %v", err)
	}
	if pt.X != 288 || pt.Y != 640 {
		t.Fatalf("expected (288,640), got %v", pt)
	}
	// 横竖屏反转必须拒绝
	if _, err := PhysicalToVideo(image.Pt(100, 100), image.Pt(1200, 2670), image.Pt(1280, 576)); err == nil {
		t.Fatal("expected orientation mismatch error")
	}

	obs, err := ParseXML([]byte(sampleHierarchyXML), 1200, 2670, "uiautomation", false)
	if err != nil {
		t.Fatal(err)
	}
	var store SnapshotStore
	store.Save(obs, 10)
	node, phys, err := store.ResolveRef("e2", 10)
	if err != nil || node.Text != "WLAN" || phys != image.Pt(1200, 2670) {
		t.Fatalf("ResolveRef unexpected: node=%+v phys=%v err=%v", node, phys, err)
	}
	if _, _, err := store.ResolveRef("e2", 11); err == nil {
		t.Fatal("expected stale generation error")
	}
}

func TestConditionsPresentAndAbsentSafety(t *testing.T) {
	obs, err := ParseXML([]byte(sampleHierarchyXML), 1200, 2670, "uiautomation", false)
	if err != nil {
		t.Fatal(err)
	}
	if !CheckPresent(obs, []Condition{{Text: "WLAN", ID: "title"}}) {
		t.Fatal("expected present match with compact ID")
	}
	if CheckPresent(obs, []Condition{{Text: "WLAN", Trait: "checked"}}) {
		t.Fatal("expected AND mismatch when trait is missing")
	}
	absent, readable := CheckAbsent(obs, []Condition{{Text: "Loading"}})
	if !absent || !readable {
		t.Fatalf("expected absent=true readable=true, got absent=%v readable=%v", absent, readable)
	}
	// 受保护或仅系统状态栏页面绝不可让 absent 误通过
	protObs := *obs
	protObs.Protected = true
	if absent, readable := CheckAbsent(&protObs, []Condition{{Text: "Loading"}}); absent || readable {
		t.Fatalf("protected screen must not pass absent: absent=%v readable=%v", absent, readable)
	}
	sysOnly := &Observation{
		Width:  1080,
		Height: 2400,
		Nodes:  []Node{{Package: "com.android.systemui", Text: "12:00"}},
	}
	if absent, readable := CheckAbsent(sysOnly, []Condition{{Text: "Loading"}}); absent || readable {
		t.Fatalf("systemui-only screen must not pass absent: absent=%v readable=%v", absent, readable)
	}
}

func TestAnnotateFrame(t *testing.T) {
	obs, err := ParseXML([]byte(sampleHierarchyXML), 1200, 2670, "uiautomation", false)
	if err != nil {
		t.Fatal(err)
	}
	src := image.NewRGBA(image.Rect(0, 0, 576, 1280))
	for y := 0; y < 1280; y++ {
		for x := 0; x < 576; x++ {
			src.SetRGBA(x, y, color.RGBA{R: 10, G: 20, B: 30, A: 255})
		}
	}
	out := AnnotateFrame(src, obs)
	if out.Bounds() != src.Bounds() {
		t.Fatalf("bounds mismatch: %v", out.Bounds())
	}
	// 验证至少有像素被绘制了标注边框/徽章，且原图未被原地改写
	changed := 0
	for i := 0; i < len(out.Pix); i += 4 {
		if out.Pix[i] != src.Pix[i] || out.Pix[i+1] != src.Pix[i+1] || out.Pix[i+2] != src.Pix[i+2] {
			changed++
		}
	}
	if changed == 0 {
		t.Fatal("expected AnnotateFrame to draw markers on clickable nodes")
	}
	if src.RGBAAt(100, 100) != (color.RGBA{R: 10, G: 20, B: 30, A: 255}) {
		t.Fatal("source frame should not be mutated")
	}
}
