package editor

import (
	"github.com/egoist/mygo/internal/diff"
	"github.com/egoist/mygo/internal/rope"
)

// DiffComparison is a comparison of two texts made ahead of showing them,
// as on a goroutine while the UI thread goes on: comparing the texts of a
// file of megabytes takes a fraction of a second or more (Posse).
type DiffComparison struct {
	old, new    string
	hunks       []diff.Hunk
	ignoreSpace bool
	eol         bool
}

// CompareTexts compares old and new as a read-only DiffState showing them would,
// whitespace-blind when ignoreSpace is set. It is safe to call from any
// goroutine (Posse).
func CompareTexts(old, new string, ignoreSpace bool) *DiffComparison {
	m := diffModel{ignoreWhitespace: ignoreSpace, eol: true}
	o, n := lf(old), lf(new)
	hunks := m.compare(rope.New(o), rope.New(n))
	return &DiffComparison{old: o, new: n, hunks: hunks, ignoreSpace: ignoreSpace, eol: true}
}

// UseComparison has the next comparison of the whole texts take c's
// hunks rather than compare them again, when Old and New then hold the
// texts c compared and IgnoreWhitespace is as c had it; otherwise c is
// dropped and they are compared as usual (Posse).
func (d *DiffState) UseComparison(c *DiffComparison) { d.model.ahead = c }

// takeAhead adopts the comparison made ahead when it is of these texts.
func (d *diffModel) takeAhead(oldText, newText rope.Text) bool {
	c := d.ahead
	d.ahead = nil
	if c == nil || c.ignoreSpace != d.ignoreWhitespace || c.eol != d.eol ||
		oldText.Len() != len(c.old) || newText.Len() != len(c.new) ||
		oldText.String() != c.old || newText.String() != c.new {
		return false
	}
	d.job = nil
	d.hunks = c.hunks
	return true
}
