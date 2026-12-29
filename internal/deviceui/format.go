package deviceui

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	MaxQueryRunes = 200
	MaxLimitNodes = 500
	MaxTextLines  = 200
	MaxTextBytes  = 32 * 1024
)

type FilterOptions struct {
	Query    string
	HasQuery bool
	Limit    int
}

type FilteredObservation struct {
	Observation    *Observation
	Nodes          []Node
	CandidateCount int
	MatchedCount   int
	Truncated      bool
}

func Filter(obs *Observation, opts FilterOptions) (FilteredObservation, error) {
	if obs == nil {
		return FilteredObservation{}, errors.New("missing Android observation")
	}
	query := strings.TrimSpace(opts.Query)
	if opts.HasQuery && query == "" {
		return FilteredObservation{}, errors.New("query cannot be empty or whitespace")
	}
	if utf8.RuneCountInString(query) > MaxQueryRunes {
		return FilteredObservation{}, fmt.Errorf("query exceeds %d characters", MaxQueryRunes)
	}
	if opts.Limit < 0 || opts.Limit > MaxLimitNodes {
		return FilteredObservation{}, fmt.Errorf("limit must be between 1 and %d", MaxLimitNodes)
	}

	candidates := obs.Nodes
	var matched []Node
	if query == "" {
		matched = candidates
	} else {
		needle := strings.ToLower(query)
		matched = make([]Node, 0, len(candidates))
		for _, n := range candidates {
			if matchesQuery(n, obs.ForegroundPackage, needle) {
				matched = append(matched, n)
			}
		}
	}

	shown := matched
	truncated := false
	if opts.Limit > 0 && len(shown) > opts.Limit {
		shown = shown[:opts.Limit]
		truncated = true
	}
	return FilteredObservation{
		Observation:    obs,
		Nodes:          shown,
		CandidateCount: len(candidates),
		MatchedCount:   len(matched),
		Truncated:      truncated,
	}, nil
}

func matchesQuery(n Node, foregroundPackage, needle string) bool {
	if strings.Contains(strings.ToLower(n.Text), needle) {
		return true
	}
	if strings.Contains(strings.ToLower(n.Label), needle) {
		return true
	}
	if strings.Contains(strings.ToLower(n.ResourceID), needle) {
		return true
	}
	if compact := n.CompactID(foregroundPackage); compact != n.ResourceID && strings.Contains(strings.ToLower(compact), needle) {
		return true
	}
	return false
}

// FormatText 将观察结果投影为紧凑文本，控制在 200 行 / 32 KiB 预算内，并明确标注省略数避免模型误判。
func FormatText(f FilteredObservation) string {
	obs := f.Observation
	if obs == nil {
		return ""
	}
	var out strings.Builder
	pkg := "null"
	if obs.ForegroundPackage != "" {
		pkg = quoteJSON(obs.ForegroundPackage)
	}
	fmt.Fprintf(&out, "snapshot=%s generation=%d screen=%dx%d package=%s source=%s protected=%t",
		obs.SnapshotID, obs.Generation, obs.Width, obs.Height, pkg, obs.Source, obs.Protected)
	if obs.Tag != "" {
		fmt.Fprintf(&out, " tag=%s", obs.Tag)
	}
	out.WriteByte('\n')

	shown := 0
	nodeBytes := 0
	for _, n := range f.Nodes {
		line := formatNodeLine(n, obs.ForegroundPackage)
		lineSize := len(line) + 1
		if shown >= MaxTextLines || nodeBytes+lineSize > MaxTextBytes {
			break
		}
		out.WriteString(line)
		out.WriteByte('\n')
		shown++
		nodeBytes += lineSize
	}
	omitted := f.MatchedCount - shown
	truncated := f.Truncated || omitted > 0
	fmt.Fprintf(&out, "nodes: candidates=%d matched=%d shown=%d truncated=%t omitted=%d\n",
		f.CandidateCount, f.MatchedCount, shown, truncated, omitted)
	return out.String()
}

func formatNodeLine(n Node, foregroundPackage string) string {
	var parts []string
	if n.Ref != "" {
		parts = append(parts, "["+n.Ref+"]")
	}
	nodeType := n.Type
	if nodeType == "" {
		nodeType = "Unknown"
	}
	if strings.ContainsAny(nodeType, " \t\r\n\"\\") {
		nodeType = quoteJSON(nodeType)
	}
	parts = append(parts, nodeType)
	if n.Text != "" {
		parts = append(parts, "text="+quoteJSON(n.Text))
	}
	if n.Label != "" && n.Label != n.Text {
		parts = append(parts, "label="+quoteJSON(n.Label))
	}
	if cid := n.CompactID(foregroundPackage); cid != "" {
		parts = append(parts, "id="+quoteJSON(cid))
	}
	parts = append(parts, fmt.Sprintf("bounds=%d,%d,%d,%d", n.Bounds.Left, n.Bounds.Top, n.Bounds.Right, n.Bounds.Bottom))
	parts = append(parts, n.Traits...)
	return strings.Join(parts, " ")
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
