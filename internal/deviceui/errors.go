package deviceui

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// 移动端插件统一结构化错误码（小写 snake，对齐 internal/rpc 常量约定）。
const (
	ErrCodeSnapshotChanged      = "snapshot_changed"
	ErrCodeIncompleteSnapshot   = "incomplete_snapshot"
	ErrCodeAmbiguousSelector    = "ambiguous_selector"
	ErrCodeElementNotFound      = "element_not_found"
	ErrCodeElementDisabled      = "element_disabled"
	ErrCodeManualControl        = "manual_control"
	ErrCodeExpectationTimeout   = "expectation_timeout"
	ErrCodeUnsupportedOperation = "unsupported_operation"
	ErrCodeExecutionFailed      = "execution_failed"
	ErrCodeOutcomeUnknown       = "outcome_unknown"
)

// 错误阶段。
const (
	PhasePreflight = "preflight"
	PhaseExecute   = "execute"
	PhaseObserve   = "observe"
)

// 操作对设备状态产生的实际效果。
const (
	EffectNone    = "none"
	EffectApplied = "applied"
	EffectUnknown = "unknown"
)

// CandidateSummary 在歧义匹配时返回候选节点摘要，帮助调用方收窄选择器。
type CandidateSummary struct {
	Ref    string   `json:"ref,omitempty"`
	Type   string   `json:"type,omitempty"`
	Text   string   `json:"text,omitempty"`
	Label  string   `json:"label,omitempty"`
	ID     string   `json:"id,omitempty"`
	Bounds Rect     `json:"bounds"`
	Traits []string `json:"traits,omitempty"`
}

// BatchStepResult 记录批量执行中每一步的完成状态与效果，便于失败后避免重复执行已完成步骤。
type BatchStepResult struct {
	Index  int    `json:"index"`
	Action string `json:"action"`
	OK     bool   `json:"ok"`
	Effect string `json:"effect"`
	Error  string `json:"error,omitempty"`
}

// ActionError 是移动端插件与守护进程共用的结构化错误。
type ActionError struct {
	Code           string             `json:"code"`
	Message        string             `json:"message"`
	Phase          string             `json:"phase,omitempty"`
	Effect         string             `json:"effect,omitempty"`
	Retryable      bool               `json:"retryable"`
	Reason         string             `json:"reason,omitempty"`
	Candidates     []CandidateSummary `json:"candidates,omitempty"`
	Steps          []BatchStepResult  `json:"steps,omitempty"`
	CompletedSteps *int               `json:"completedSteps,omitempty"`
	FailedStep     *int               `json:"failedStep,omitempty"`
	Cause          error              `json:"-"`
}

func (e *ActionError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func (e *ActionError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// NewActionError 按 phase 和 effect 推导默认可重试语义：只有未产生副作用的预检阶段失败才安全重试。
func NewActionError(code, phase, effect, message string) *ActionError {
	return &ActionError{
		Code:      code,
		Message:   message,
		Phase:     phase,
		Effect:    effect,
		Retryable: phase == PhasePreflight && effect == EffectNone,
	}
}

// WrapActionError 保留原始错误链并附加结构化字段。
func WrapActionError(code, phase, effect string, err error) *ActionError {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	ae := NewActionError(code, phase, effect, msg)
	ae.Cause = err
	return ae
}

// WithBatchProgress 为批量执行失败附加逐步结果、已完成步数与失败步索引。
func (e *ActionError) WithBatchProgress(steps []BatchStepResult, completed, failed int) *ActionError {
	if e == nil {
		return nil
	}
	e.Steps = steps
	c := completed
	f := failed
	e.CompletedSteps = &c
	e.FailedStep = &f
	return e
}

// NormalizeError 将任意 error 规整为 ActionError，未显式标记的普通错误归入 execution_failed。
func NormalizeError(err error) *ActionError {
	if err == nil {
		return nil
	}
	var ae *ActionError
	if errors.As(err, &ae) {
		cp := *ae
		if cp.Message == "" {
			cp.Message = err.Error()
		}
		if cp.Code == "" {
			cp.Code = ErrCodeExecutionFailed
		}
		return &cp
	}
	return &ActionError{
		Code:      ErrCodeExecutionFailed,
		Message:   err.Error(),
		Phase:     PhaseExecute,
		Effect:    EffectUnknown,
		Retryable: false,
		Cause:     err,
	}
}

// MarshalErrorJSON 将错误序列化为统一的 stdout JSON 错误信封。
// 当效果未知时同步在顶层输出 outcome_unknown=true 与 retry_safe=false，保持向后兼容。
func MarshalErrorJSON(err error) []byte {
	ae := NormalizeError(err)
	payload := map[string]any{
		"ok":    false,
		"error": ae,
	}
	if ae.Effect == EffectUnknown && ae.Code == ErrCodeOutcomeUnknown {
		payload["outcome_unknown"] = true
		payload["retry_safe"] = false
	}
	b, _ := json.Marshal(payload)
	return b
}

// FormatActionErrorText 为 CLI stderr 文本模式输出带稳定 [code] 前缀的错误消息。
func FormatActionErrorText(err error) string {
	if err == nil {
		return ""
	}
	var ae *ActionError
	if errors.As(err, &ae) && ae.Code != "" {
		msg := ae.Message
		if msg == "" {
			msg = err.Error()
		}
		if strings.HasPrefix(msg, "["+ae.Code+"]") {
			return msg
		}
		return fmt.Sprintf("[%s] %s", ae.Code, msg)
	}
	return err.Error()
}
