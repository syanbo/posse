package mobile

import (
	"encoding/json"
	"strings"

	"posse/internal/snippets"
)

// SnippetsProvider 是可选接口，供常驻进程向手机暴露本机常用提示词片段库的读写与版本号同步。
type SnippetsProvider interface {
	SnippetsRev() int64
	SnippetsList(locale string) snippets.ListResult
	SnippetsSave(locale, id, title, text string, pinned bool) (snippets.MutateResult, error)
	SnippetsDelete(locale, id string) (snippets.MutateResult, error)
	SnippetsReorder(locale string, ids []string, pinnedIDs []string, hasPinned bool) (snippets.MutateResult, error)
}

func (c *conn) snippetsMethod(req request, p json.RawMessage) bool {
	switch req.Method {
	case "snippets.list", "snippets.save", "snippets.delete", "snippets.reorder":
	default:
		return false
	}
	sp, ok := c.srv.host.(SnippetsProvider)
	if !ok || !c.hasCapability("posse.snippets.v1") {
		c.failHigh(req.ID, "method_not_found", "Unknown method: "+req.Method)
		return true
	}
	fallbackLocale := func(loc string) string {
		if strings.TrimSpace(loc) != "" {
			return loc
		}
		return string(c.language())
	}

	switch req.Method {
	case "snippets.list":
		var a struct {
			Locale string `json:"locale"`
		}
		if len(p) > 0 {
			if err := json.Unmarshal(p, &a); err != nil {
				c.failHigh(req.ID, "invalid_params", err.Error())
				return true
			}
		}
		loc := fallbackLocale(a.Locale)
		c.async(req.ID, func() error {
			return c.reply(req.ID, sp.SnippetsList(loc))
		})
		return true

	case "snippets.save":
		var a struct {
			ID     string `json:"id"`
			Title  string `json:"title"`
			Text   string `json:"text"`
			Pinned bool   `json:"pinned"`
			Locale string `json:"locale"`
		}
		if len(p) == 0 {
			c.failHigh(req.ID, "invalid_params", "params required")
			return true
		}
		if err := json.Unmarshal(p, &a); err != nil {
			c.failHigh(req.ID, "invalid_params", err.Error())
			return true
		}
		loc := fallbackLocale(a.Locale)
		c.async(req.ID, func() error {
			res, err := sp.SnippetsSave(loc, a.ID, a.Title, a.Text, a.Pinned)
			c.replyOrFail(req.ID, res, err)
			return nil
		})
		return true

	case "snippets.delete":
		var a struct {
			ID     string `json:"id"`
			Locale string `json:"locale"`
		}
		if len(p) == 0 {
			c.failHigh(req.ID, "invalid_params", "params required")
			return true
		}
		if err := json.Unmarshal(p, &a); err != nil {
			c.failHigh(req.ID, "invalid_params", err.Error())
			return true
		}
		loc := fallbackLocale(a.Locale)
		c.async(req.ID, func() error {
			res, err := sp.SnippetsDelete(loc, a.ID)
			c.replyOrFail(req.ID, res, err)
			return nil
		})
		return true

	case "snippets.reorder":
		var a struct {
			IDs       []string `json:"ids"`
			PinnedIDs []string `json:"pinnedIds"`
			Locale    string   `json:"locale"`
		}
		if len(p) == 0 {
			c.failHigh(req.ID, "invalid_params", "params required")
			return true
		}
		if err := json.Unmarshal(p, &a); err != nil {
			c.failHigh(req.ID, "invalid_params", err.Error())
			return true
		}
		var rawMap map[string]json.RawMessage
		_ = json.Unmarshal(p, &rawMap)
		_, hasPinned := rawMap["pinnedIds"]
		loc := fallbackLocale(a.Locale)
		c.async(req.ID, func() error {
			res, err := sp.SnippetsReorder(loc, a.IDs, a.PinnedIDs, hasPinned)
			c.replyOrFail(req.ID, res, err)
			return nil
		})
		return true
	}
	return false
}
