package daemon

import (
	"context"
	"encoding/json"
	"errors"

	"posse/internal/rpc"
	"posse/internal/snippets"
)

func (d *Daemon) snippetsRevision() int64 {
	return d.snippetsRev.Load()
}

func (d *Daemon) initSnippetsRev() {
	d.snippetsMu.Lock()
	defer d.snippetsMu.Unlock()
	if _, rev, fromDefault, err := snippets.LoadDetail(d.cfg.Home, snippets.MessagesFor("zh-Hans")); err == nil && !fromDefault && rev > d.snippetsRev.Load() {
		d.snippetsRev.Store(rev)
	}
}

func (d *Daemon) loadSnippetsLocked(locale string) (items []snippets.Item, rev int64, fromDefault bool, corrupt bool, loadErr string) {
	l := snippets.MessagesFor(locale)
	items, diskRev, fromDefault, err := snippets.LoadDetail(d.cfg.Home, l)
	if err != nil {
		return []snippets.Item{}, d.snippetsRev.Load(), false, true, snippets.FileName + ": " + err.Error()
	}
	cur := d.snippetsRev.Load()
	if !fromDefault && diskRev > cur {
		d.snippetsRev.Store(diskRev)
		cur = diskRev
	}
	return items, cur, fromDefault, false, ""
}

func (d *Daemon) persistSnippetsLocked(corrupt bool, items []snippets.Item) (int64, error) {
	if corrupt {
		if err := snippets.BackupCorrupt(d.cfg.Home); err != nil {
			return 0, err
		}
	}
	nextRev := d.snippetsRev.Load() + 1
	if err := snippets.Save(d.cfg.Home, nextRev, items); err != nil {
		return 0, err
	}
	d.snippetsRev.Store(nextRev)
	return nextRev, nil
}

func (d *Daemon) snippetsListData(locale string) snippets.ListResult {
	d.snippetsMu.Lock()
	items, rev, fromDefault, corrupt, loadErr := d.loadSnippetsLocked(locale)
	d.snippetsMu.Unlock()
	return snippets.ListResult{
		Rev:         rev,
		Items:       items,
		FromDefault: fromDefault,
		Corrupt:     corrupt,
		LoadErr:     loadErr,
	}
}

func (d *Daemon) snippetsSaveData(locale, id, title, text string, pinned bool) (snippets.MutateResult, error) {
	d.snippetsMu.Lock()
	items, _, fromDefault, corrupt, _ := d.loadSnippetsLocked(locale)
	nextItems, saved, err := snippets.Upsert(items, fromDefault, id, title, text, pinned)
	if err != nil {
		d.snippetsMu.Unlock()
		switch {
		case errors.Is(err, snippets.ErrEmptyText):
			return snippets.MutateResult{}, rpc.Errorf(rpc.CodeBadRequest, "snippet text is required")
		case errors.Is(err, snippets.ErrNotFound):
			return snippets.MutateResult{}, rpc.Errorf(rpc.CodeNotFound, "snippet not found")
		default:
			return snippets.MutateResult{}, err
		}
	}
	rev, err := d.persistSnippetsLocked(corrupt, nextItems)
	d.snippetsMu.Unlock()
	if err != nil {
		return snippets.MutateResult{}, err
	}
	d.emitEvent("snippets", "updated", saved.ID, rev)
	return snippets.MutateResult{Rev: rev, Item: &saved, Items: nextItems}, nil
}

func (d *Daemon) snippetsDeleteData(locale, id string) (snippets.MutateResult, error) {
	if id == "" {
		return snippets.MutateResult{}, rpc.Errorf(rpc.CodeBadRequest, "snippet id is required")
	}
	d.snippetsMu.Lock()
	items, _, _, corrupt, _ := d.loadSnippetsLocked(locale)
	nextItems, _ := snippets.Delete(items, id)
	rev, err := d.persistSnippetsLocked(corrupt, nextItems)
	d.snippetsMu.Unlock()
	if err != nil {
		return snippets.MutateResult{}, err
	}
	d.emitEvent("snippets", "updated", id, rev)
	return snippets.MutateResult{Rev: rev, Items: nextItems}, nil
}

func (d *Daemon) snippetsReorderData(locale string, ids []string, pinnedIDs []string, hasPinned bool) (snippets.MutateResult, error) {
	d.snippetsMu.Lock()
	items, _, _, corrupt, _ := d.loadSnippetsLocked(locale)
	nextItems := snippets.Reorder(items, ids, pinnedIDs, hasPinned)
	rev, err := d.persistSnippetsLocked(corrupt, nextItems)
	d.snippetsMu.Unlock()
	if err != nil {
		return snippets.MutateResult{}, err
	}
	d.emitEvent("snippets", "updated", "", rev)
	return snippets.MutateResult{Rev: rev, Items: nextItems}, nil
}

func (d *Daemon) snippetsList(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Locale string `json:"locale"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid snippets.list params")
		}
	}
	return d.snippetsListData(p.Locale), nil
}

func (d *Daemon) snippetsSave(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "snippets.save"); err != nil {
		return nil, err
	}
	var p struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Text   string `json:"text"`
		Pinned bool   `json:"pinned"`
		Locale string `json:"locale"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid snippets.save params")
	}
	return d.snippetsSaveData(p.Locale, p.ID, p.Title, p.Text, p.Pinned)
}

func (d *Daemon) snippetsDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "snippets.delete"); err != nil {
		return nil, err
	}
	var p struct {
		ID     string `json:"id"`
		Locale string `json:"locale"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid snippets.delete params")
	}
	return d.snippetsDeleteData(p.Locale, p.ID)
}

func (d *Daemon) snippetsReorder(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "snippets.reorder"); err != nil {
		return nil, err
	}
	var p struct {
		IDs       []string `json:"ids"`
		PinnedIDs []string `json:"pinnedIds"`
		Locale    string   `json:"locale"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid snippets.reorder params")
	}
	var rawMap map[string]json.RawMessage
	_ = json.Unmarshal(raw, &rawMap)
	_, hasPinned := rawMap["pinnedIds"]
	return d.snippetsReorderData(p.Locale, p.IDs, p.PinnedIDs, hasPinned)
}
