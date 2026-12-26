package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxReadMessages    = 30
	MaxReadMessageByte = 4 << 10  // 单条消息上限 4 KiB
	MaxReadTotalBytes  = 16 << 10 // 单次返回正文合计上限 16 KiB
)

var ErrInvalidRange = errors.New("invalid history read range")

type ReadMessage struct {
	Seq       int       `json:"seq"`
	Role      string    `json:"role"`
	Text      string    `json:"text"`
	At        time.Time `json:"at,omitzero"`
	Truncated bool      `json:"truncated,omitempty"`
}

type ReadOptions struct {
	Around *int
	Before int
	After  int
	From   *int
	To     *int
	Tools  bool
}

type ReadResult struct {
	Messages     []ReadMessage `json:"messages"`
	Total        int           `json:"total"`
	AnchorSeq    *int          `json:"anchorSeq,omitempty"`
	AnchorRole   string        `json:"anchorRole,omitempty"`
	AnchorHidden bool          `json:"anchorHidden,omitempty"`
	Truncated    bool          `json:"truncated,omitempty"`
}

func (o ReadOptions) validate() error {
	hasAround := o.Around != nil
	hasRange := o.From != nil || o.To != nil
	if hasAround && hasRange {
		return fmt.Errorf("%w: cannot combine --around with --from/--to", ErrInvalidRange)
	}
	if !hasAround && !hasRange {
		return fmt.Errorf("%w: either --around or --from/--to is required", ErrInvalidRange)
	}
	if hasAround {
		if *o.Around < 0 {
			return fmt.Errorf("%w: --around sequence must be >= 0", ErrInvalidRange)
		}
		if o.Before < 0 || o.After < 0 {
			return fmt.Errorf("%w: --before and --after must be >= 0", ErrInvalidRange)
		}
		return nil
	}
	if o.From == nil || o.To == nil {
		return fmt.Errorf("%w: --from and --to must be specified together", ErrInvalidRange)
	}
	if *o.From < 0 || *o.To < 0 {
		return fmt.Errorf("%w: --from and --to must be >= 0", ErrInvalidRange)
	}
	if *o.From > *o.To {
		return fmt.Errorf("%w: --from (%d) must not exceed --to (%d)", ErrInvalidRange, *o.From, *o.To)
	}
	return nil
}

// Read 按原始消息序号区间或锚点邻域有界读取会话消息，始终排除 reasoning 记录。
func (x *Index) Read(ctx context.Context, s Session, o ReadOptions) (ReadResult, error) {
	if err := o.validate(); err != nil {
		return ReadResult{}, err
	}
	if ok, err := x.ready(ctx); !ok {
		if err == nil {
			err = ErrNotFound
		}
		return ReadResult{}, err
	}
	segs, total, err := x.readSegments(ctx, s)
	if err != nil {
		return ReadResult{}, err
	}
	roleClause := "m.role IN ('user', 'assistant')"
	if o.Tools {
		roleClause = "m.role IN ('user', 'assistant', 'tool')"
	}
	if o.Around != nil {
		return x.readAround(ctx, segs, total, roleClause, o)
	}
	return x.readRange(ctx, segs, total, roleClause, *o.From, *o.To)
}

func (x *Index) readSegments(ctx context.Context, s Session) ([]part, int, error) {
	ps, err := x.parts(ctx, s)
	if err != nil {
		return nil, 0, err
	}
	if ps != nil {
		var nonEmpty []part
		total := 0
		for _, p := range ps {
			if p.count > 0 {
				nonEmpty = append(nonEmpty, p)
				total = p.offset + p.count
			}
		}
		if total <= 0 {
			return nil, 0, ErrNotFound
		}
		return nonEmpty, total, nil
	}
	var p part
	p.path = s.Path
	err = x.db.QueryRowContext(ctx,
		`SELECT s.id, COALESCE((SELECT MAX(seq) + 1 FROM messages WHERE session = s.id), 0) FROM sessions s WHERE s.path = ?`,
		s.Path,
	).Scan(&p.id, &p.count)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && p.count <= 0) {
		return nil, 0, ErrNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	return []part{p}, p.count, nil
}

func (x *Index) readAround(ctx context.Context, segs []part, total int, roleClause string, o ReadOptions) (ReadResult, error) {
	anchor := *o.Around
	if anchor >= total {
		return ReadResult{}, fmt.Errorf("%w: anchor sequence %d out of range (0..%d)", ErrInvalidRange, anchor, total-1)
	}
	res := ReadResult{
		Messages:  []ReadMessage{},
		Total:     total,
		AnchorSeq: &anchor,
	}

	// 定位锚点所在分段，单行查出锚点自身角色与文本。
	anchorIdx := len(segs) - 1
	for i, seg := range segs {
		if anchor < seg.offset+seg.count {
			anchorIdx = i
			break
		}
	}
	var centerMsg *ReadMessage
	anchorSeg := segs[anchorIdx]
	if anchor >= anchorSeg.offset && anchor < anchorSeg.offset+anchorSeg.count {
		var role, text string
		var at int64
		err := x.db.QueryRowContext(ctx,
			`SELECT role, at, text FROM messages WHERE session = ? AND seq = ?`,
			anchorSeg.id, anchor-anchorSeg.offset,
		).Scan(&role, &at, &text)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			res.AnchorHidden = true
		case err != nil:
			return ReadResult{}, err
		default:
			res.AnchorRole = role
			visible := role == "user" || role == "assistant" || (o.Tools && role == "tool")
			if visible {
				clipped, trunc := clipUTF8Bytes(text, MaxReadMessageByte)
				centerMsg = &ReadMessage{
					Seq:       anchor,
					Role:      role,
					Text:      clipped,
					At:        fromMS(at),
					Truncated: trunc,
				}
			} else {
				res.AnchorHidden = true
			}
		}
	} else {
		res.AnchorHidden = true
	}

	// 向左按 seq DESC 取最多 min(Before, MaxReadMessages+1) 条可见消息（顺序为离锚点由近到远）。
	var leftNear []ReadMessage
	overflow := false
	if o.Before > 0 {
		wantLeft := min(o.Before, MaxReadMessages+1)
		for i := anchorIdx; i >= 0 && len(leftNear) < wantLeft; i-- {
			seg := segs[i]
			need := wantLeft - len(leftNear)
			var rows *sql.Rows
			var err error
			if i == anchorIdx {
				rows, err = x.db.QueryContext(ctx,
					`SELECT m.seq, m.role, m.at, m.text FROM messages m WHERE m.session = ? AND m.seq < ? AND `+roleClause+` ORDER BY m.seq DESC LIMIT ?`,
					seg.id, anchor-seg.offset, need,
				)
			} else {
				rows, err = x.db.QueryContext(ctx,
					`SELECT m.seq, m.role, m.at, m.text FROM messages m WHERE m.session = ? AND `+roleClause+` ORDER BY m.seq DESC LIMIT ?`,
					seg.id, need,
				)
			}
			if err != nil {
				return ReadResult{}, err
			}
			batch, err := scanReadMessages(rows, seg.offset)
			if err != nil {
				return ReadResult{}, err
			}
			leftNear = append(leftNear, batch...)
		}
		if len(leftNear) > MaxReadMessages {
			leftNear = leftNear[:MaxReadMessages]
			overflow = true
		}
	}

	// 向右按 seq ASC 取最多 min(After, MaxReadMessages+1) 条可见消息（顺序为离锚点由近到远）。
	var rightNear []ReadMessage
	if o.After > 0 {
		wantRight := min(o.After, MaxReadMessages+1)
		for i := anchorIdx; i < len(segs) && len(rightNear) < wantRight; i++ {
			seg := segs[i]
			need := wantRight - len(rightNear)
			var rows *sql.Rows
			var err error
			if i == anchorIdx {
				rows, err = x.db.QueryContext(ctx,
					`SELECT m.seq, m.role, m.at, m.text FROM messages m WHERE m.session = ? AND m.seq > ? AND `+roleClause+` ORDER BY m.seq ASC LIMIT ?`,
					seg.id, anchor-seg.offset, need,
				)
			} else {
				rows, err = x.db.QueryContext(ctx,
					`SELECT m.seq, m.role, m.at, m.text FROM messages m WHERE m.session = ? AND `+roleClause+` ORDER BY m.seq ASC LIMIT ?`,
					seg.id, need,
				)
			}
			if err != nil {
				return ReadResult{}, err
			}
			batch, err := scanReadMessages(rows, seg.offset)
			if err != nil {
				return ReadResult{}, err
			}
			rightNear = append(rightNear, batch...)
		}
		if len(rightNear) > MaxReadMessages {
			rightNear = rightNear[:MaxReadMessages]
			overflow = true
		}
	}

	// 以锚点为中心向两侧对称扩张预算，确保锚点及紧邻上下文不被外围长消息挤掉，且两侧各自连续无伪跳号。
	truncated := overflow
	usedCount := 0
	usedBytes := 0
	if centerMsg != nil {
		usedCount = 1
		usedBytes = len(centerMsg.Text)
		if centerMsg.Truncated {
			truncated = true
		}
	}
	li, ri := 0, 0
	leftStopped, rightStopped := false, false
	for (!leftStopped && li < len(leftNear)) || (!rightStopped && ri < len(rightNear)) {
		if !leftStopped && li < len(leftNear) {
			m := leftNear[li]
			if usedCount < MaxReadMessages && usedBytes+len(m.Text) <= MaxReadTotalBytes {
				usedCount++
				usedBytes += len(m.Text)
				if m.Truncated {
					truncated = true
				}
				li++
			} else {
				leftStopped = true
				truncated = true
			}
		}
		if !rightStopped && ri < len(rightNear) {
			m := rightNear[ri]
			if usedCount < MaxReadMessages && usedBytes+len(m.Text) <= MaxReadTotalBytes {
				usedCount++
				usedBytes += len(m.Text)
				if m.Truncated {
					truncated = true
				}
				ri++
			} else {
				rightStopped = true
				truncated = true
			}
		}
	}

	pickedLeft := leftNear[:li]
	slices.Reverse(pickedLeft)
	out := make([]ReadMessage, 0, usedCount)
	out = append(out, pickedLeft...)
	if centerMsg != nil {
		out = append(out, *centerMsg)
	}
	out = append(out, rightNear[:ri]...)
	res.Messages = out
	res.Truncated = truncated
	return res, nil
}

func (x *Index) readRange(ctx context.Context, segs []part, total int, roleClause string, from, to int) (ReadResult, error) {
	if from >= total {
		return ReadResult{}, fmt.Errorf("%w: --from sequence %d out of range (0..%d)", ErrInvalidRange, from, total-1)
	}
	if to >= total {
		to = total - 1
	}
	res := ReadResult{
		Messages: []ReadMessage{},
		Total:    total,
	}
	usedBytes := 0
	for _, seg := range segs {
		segStart := seg.offset
		segEnd := seg.offset + seg.count - 1
		if segEnd < from || segStart > to {
			continue
		}
		localFrom := max(0, from-seg.offset)
		localTo := min(seg.count-1, to-seg.offset)
		limit := (MaxReadMessages - len(res.Messages)) + 1
		rows, err := x.db.QueryContext(ctx,
			`SELECT m.seq, m.role, m.at, m.text FROM messages m WHERE m.session = ? AND m.seq >= ? AND m.seq <= ? AND `+roleClause+` ORDER BY m.seq ASC LIMIT ?`,
			seg.id, localFrom, localTo, limit,
		)
		if err != nil {
			return ReadResult{}, err
		}
		batch, err := scanReadMessages(rows, seg.offset)
		if err != nil {
			return ReadResult{}, err
		}
		for _, m := range batch {
			if len(res.Messages) >= MaxReadMessages || usedBytes+len(m.Text) > MaxReadTotalBytes {
				res.Truncated = true
				return res, nil
			}
			if m.Truncated {
				res.Truncated = true
			}
			usedBytes += len(m.Text)
			res.Messages = append(res.Messages, m)
		}
	}
	return res, nil
}

func scanReadMessages(rows *sql.Rows, offset int) ([]ReadMessage, error) {
	defer rows.Close()
	var out []ReadMessage
	for rows.Next() {
		var seq int
		var role, text string
		var at int64
		if err := rows.Scan(&seq, &role, &at, &text); err != nil {
			return nil, err
		}
		clipped, trunc := clipUTF8Bytes(text, MaxReadMessageByte)
		out = append(out, ReadMessage{
			Seq:       seq + offset,
			Role:      role,
			Text:      clipped,
			At:        fromMS(at),
			Truncated: trunc,
		})
	}
	return out, rows.Err()
}

// clipUTF8Bytes 清洗非法 UTF-8 字节后按最大字节数截断，保证输出始终为合法 UTF-8 且切点落在完整字符边界上。
func clipUTF8Bytes(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		return "", len(s) > 0
	}
	truncated := false
	if len(s) > maxBytes {
		truncated = true
		cut := maxBytes
		for cut > 0 && maxBytes-cut < utf8.UTFMax && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\ufffd")
		if len(s) > maxBytes {
			truncated = true
			cut := maxBytes
			for cut > 0 && !utf8.RuneStart(s[cut]) {
				cut--
			}
			s = s[:cut]
		}
	}
	return s, truncated
}
