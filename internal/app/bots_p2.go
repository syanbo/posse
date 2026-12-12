package app

import "strings"

func appendRoleMemoryNote(existing, draft string) string {
	note := strings.TrimSpace(draft)
	if note == "" {
		return existing
	}
	if !strings.HasPrefix(note, "- ") && !strings.HasPrefix(note, "* ") {
		note = "- " + note
	}
	cur := strings.TrimSpace(existing)
	if cur == "" {
		return note
	}
	return cur + "\n" + note
}
