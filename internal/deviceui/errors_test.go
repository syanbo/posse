package deviceui

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestActionErrorSerializationAndRetryable(t *testing.T) {
	pre := NewActionError(ErrCodeAmbiguousSelector, PhasePreflight, EffectNone, "matched 2 buttons")
	if !pre.Retryable {
		t.Fatalf("expected preflight+none error to be retryable")
	}
	applied := NewActionError(ErrCodeExpectationTimeout, PhaseObserve, EffectApplied, "tap applied but expected text absent")
	if applied.Retryable {
		t.Fatalf("expected observe+applied error not to be retryable")
	}
	raw := MarshalErrorJSON(applied)
	var envelope struct {
		OK             bool        `json:"ok"`
		OutcomeUnknown bool        `json:"outcome_unknown"`
		Error          ActionError `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if envelope.OK || envelope.OutcomeUnknown {
		t.Fatalf("unexpected envelope flags: %+v", envelope)
	}
	if envelope.Error.Code != ErrCodeExpectationTimeout || envelope.Error.Effect != EffectApplied {
		t.Fatalf("unexpected error payload: %+v", envelope.Error)
	}

	// outcome_unknown 必须在顶层保留 outcome_unknown=true 与 retry_safe=false 兼容旧调用方。
	unknown := WrapActionError(ErrCodeOutcomeUnknown, PhaseExecute, EffectUnknown, errors.New("canceled"))
	unknown.WithBatchProgress([]BatchStepResult{
		{Index: 0, Action: "tap", OK: true, Effect: EffectApplied},
		{Index: 1, Action: "fill", OK: false, Effect: EffectUnknown, Error: "canceled"},
	}, 1, 1)
	rawUnknown := MarshalErrorJSON(unknown)
	var top map[string]any
	if err := json.Unmarshal(rawUnknown, &top); err != nil {
		t.Fatalf("unmarshal unknown: %v", err)
	}
	if top["outcome_unknown"] != true || top["retry_safe"] != false {
		t.Fatalf("expected top-level outcome_unknown=true retry_safe=false, got %s", string(rawUnknown))
	}
	if got := FormatActionErrorText(unknown); !strings.HasPrefix(got, "[outcome_unknown] ") {
		t.Fatalf("FormatActionErrorText = %q, want [outcome_unknown] prefix", got)
	}
}

func TestParseXMLPasswordMaskingAndPartial(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8"?>
<hierarchy rotation="0" active-package="com.demo.app" partial="true" partial-reason="max_depth">
  <node class="android.widget.EditText" text="secret123" content-desc="Password input" password="true" focused="true" clickable="true" enabled="true" visible-to-user="true" bounds="[10,10][400,80]"/>
  <node class="android.widget.EditText" text="Enter password" showing-hint="true" content-desc="Password hint" password="true" focused="false" clickable="true" enabled="true" visible-to-user="true" bounds="[10,100][400,170]"/>
</hierarchy>`
	obs, err := ParseXML([]byte(xml), 1080, 2400, "uiautomation", false)
	if err != nil {
		t.Fatalf("ParseXML failed: %v", err)
	}
	if !obs.Partial || obs.PartialReason != "max_depth" {
		t.Fatalf("expected partial=true reason=max_depth, got partial=%v reason=%q", obs.Partial, obs.PartialReason)
	}
	if !HasFocusedPasswordField(obs) {
		t.Fatalf("expected HasFocusedPasswordField=true")
	}
	if len(obs.Nodes) != 2 {
		t.Fatalf("expected 2 nodes, got %d", len(obs.Nodes))
	}
	if obs.Nodes[0].Text != "" || obs.Nodes[0].Label != "Password input" {
		t.Fatalf("expected non-hint password text cleared and label kept, got %+v", obs.Nodes[0])
	}
	if obs.Nodes[1].Text != "Enter password" || obs.Nodes[1].Label != "Password hint" {
		t.Fatalf("expected hint text and label preserved, got %+v", obs.Nodes[1])
	}
}
