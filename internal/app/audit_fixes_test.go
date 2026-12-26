package app

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestLiveIncludesEmbeddedDiscussionTermViews(t *testing.T) {
	a := &app{}
	tv := &termView{id: "t_disc_embed"}
	tv.term = interactivePreviewShell(t, a, tv)
	a.disc.termViews = map[string]*termView{tv.id: tv}

	if !a.live(tv) {
		t.Fatal("app.live(tv) returned false for embedded discussion terminal view")
	}
	if !a.termKey(tv, tv.id, ui.Cmd, ui.KeyF) {
		t.Fatal("Cmd+F on embedded discussion terminal view was not handled")
	}
	if !tv.find.open {
		t.Fatal("Cmd+F did not open terminal find bar on embedded discussion terminal view")
	}
	if !a.termFindText(tv, "hello") || tv.find.query != "hello" {
		t.Fatalf("termFindText failed on embedded discussion terminal: query=%q", tv.find.query)
	}

	// 视图被替换后旧引用不再视为 live
	a.disc.termViews[tv.id] = &termView{id: tv.id}
	if a.live(tv) {
		t.Fatal("replaced embedded discussion terminal view should not be live")
	}
}

func TestSaveStateFileClonesDisabledPosseSkillsNoRace(t *testing.T) {
	a := &app{home: t.TempDir()}
	a.state.DisabledPosseSkills = []string{"skill-a", "skill-b", "skill-c"}

	a.saveStateFile()
	a.setPosseSkillDisabled("skill-a", false)
	uiSaveWG.Wait()

	if len(a.state.DisabledPosseSkills) != 2 {
		t.Fatalf("DisabledPosseSkills = %v, want 2 items", a.state.DisabledPosseSkills)
	}
}
