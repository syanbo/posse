package mobile

import (
	"slices"
	"testing"

	"posse/internal/snippets"
	"posse/internal/term"
)

type fakeSnippetsHost struct {
	*fakeHost
	rev         int64
	items       []snippets.Item
	fromDefault bool
	lastLocale  string
}

func (h *fakeSnippetsHost) SnippetsRev() int64 { return h.rev }

func (h *fakeSnippetsHost) SnippetsList(locale string) snippets.ListResult {
	h.lastLocale = locale
	if h.fromDefault {
		return snippets.ListResult{Rev: h.rev, Items: snippets.DefaultItems(snippets.MessagesFor(locale)), FromDefault: true}
	}
	return snippets.ListResult{Rev: h.rev, Items: slices.Clone(h.items)}
}

func (h *fakeSnippetsHost) SnippetsSave(locale, id, title, text string, pinned bool) (snippets.MutateResult, error) {
	h.lastLocale = locale
	base := h.items
	if h.fromDefault {
		base = snippets.DefaultItems(snippets.MessagesFor(locale))
	}
	next, saved, err := snippets.Upsert(base, h.fromDefault, id, title, text, pinned)
	if err != nil {
		return snippets.MutateResult{}, err
	}
	h.fromDefault = false
	h.items = next
	h.rev++
	return snippets.MutateResult{Rev: h.rev, Item: &saved, Items: slices.Clone(next)}, nil
}

func (h *fakeSnippetsHost) SnippetsDelete(locale, id string) (snippets.MutateResult, error) {
	h.lastLocale = locale
	base := h.items
	if h.fromDefault {
		base = snippets.DefaultItems(snippets.MessagesFor(locale))
	}
	next, _ := snippets.Delete(base, id)
	h.fromDefault = false
	h.items = next
	h.rev++
	return snippets.MutateResult{Rev: h.rev, Items: slices.Clone(next)}, nil
}

func (h *fakeSnippetsHost) SnippetsReorder(locale string, ids []string, pinnedIDs []string, hasPinned bool) (snippets.MutateResult, error) {
	h.lastLocale = locale
	base := h.items
	if h.fromDefault {
		base = snippets.DefaultItems(snippets.MessagesFor(locale))
	}
	next := snippets.Reorder(base, ids, pinnedIDs, hasPinned)
	h.fromDefault = false
	h.items = next
	h.rev++
	return snippets.MutateResult{Rev: h.rev, Items: slices.Clone(next)}, nil
}

func TestMobileSnippetsCapabilityAndSync(t *testing.T) {
	host := &fakeSnippetsHost{
		fakeHost:    &fakeHost{terms: map[string]*term.Terminal{}},
		fromDefault: true,
	}
	_, p := newHostPhone(t, host)

	// status.get 宣告 posse.snippets.v1 与 snippetsRev
	st := result(t, p.next(p.call("status.get", map[string]any{})))
	caps, _ := st["capabilities"].([]any)
	if !slices.ContainsFunc(caps, func(v any) bool { return v == "posse.snippets.v1" }) {
		t.Fatalf("expected posse.snippets.v1 in status capabilities: %v", caps)
	}
	if rev, _ := st["snippetsRev"].(float64); rev != 0 {
		t.Fatalf("initial snippetsRev = %v, want 0", st["snippetsRev"])
	}

	// 未声明 posse.snippets.v1 时拒绝访问
	if hidden := p.next(p.call("snippets.list", map[string]any{})); hidden["ok"] != false {
		t.Fatalf("expected method_not_found without capability, got %v", hidden)
	}

	// 声明能力且未传 locale 时应使用握手语言 en
	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1, "capabilities": []string{"posse.snippets.v1"}, "locale": "en",
	})))

	listed := result(t, p.next(p.call("snippets.list", map[string]any{})))
	if host.lastLocale != "en" {
		t.Fatalf("fallback locale = %q, want en", host.lastLocale)
	}
	items, _ := listed["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("expected 3 default items, got %v", listed)
	}

	saved := result(t, p.next(p.call("snippets.save", map[string]any{
		"title": "Pin me", "text": "Check edge cases", "pinned": true,
	})))
	if rev, _ := saved["rev"].(float64); rev != 1 {
		t.Fatalf("saved rev = %v, want 1", saved["rev"])
	}
	savedItem := saved["item"].(map[string]any)
	savedID := savedItem["id"].(string)

	// worktree.ps 捎带更新后的 snippetsRev=1
	ps := result(t, p.next(p.call("worktree.ps", map[string]any{})))
	if rev, _ := ps["snippetsRev"].(float64); rev != 1 {
		t.Fatalf("worktree.ps snippetsRev = %v, want 1", ps["snippetsRev"])
	}

	// reorder + delete
	reordered := result(t, p.next(p.call("snippets.reorder", map[string]any{
		"ids":       []string{"default_summary", savedID, "default_review", "default_restate"},
		"pinnedIds": []string{"default_summary"},
	})))
	if rev, _ := reordered["rev"].(float64); rev != 2 {
		t.Fatalf("reordered rev = %v, want 2", reordered["rev"])
	}

	deleted := result(t, p.next(p.call("snippets.delete", map[string]any{"id": savedID})))
	if rev, _ := deleted["rev"].(float64); rev != 3 {
		t.Fatalf("deleted rev = %v, want 3", deleted["rev"])
	}
}
