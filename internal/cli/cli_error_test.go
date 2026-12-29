package cli

import (
	"bytes"
	"encoding/json"
	"testing"

	"posse/internal/rpc"
)

func TestEnvFailFlattensStructuredRPCData(t *testing.T) {
	var out, errOut bytes.Buffer
	e := &env{json: true, out: &out, errOut: &errOut}
	data, _ := json.Marshal(map[string]any{
		"phase":     "execute",
		"effect":    "unknown",
		"retryable": false,
		"reason":    "manual_control",
	})
	code := e.fail(&rpc.Error{
		Code:    rpc.CodeOutcomeUnknown,
		Message: "device control reclaimed by user",
		Data:    data,
	})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal stdout: %v (%s)", err, out.String())
	}
	if got["ok"] != false || got["outcome_unknown"] != true || got["retry_safe"] != false {
		t.Fatalf("unexpected top-level envelope: %s", out.String())
	}
	errObj, ok := got["error"].(map[string]any)
	if !ok {
		t.Fatalf("missing error object: %s", out.String())
	}
	if errObj["code"] != rpc.CodeOutcomeUnknown || errObj["phase"] != "execute" || errObj["effect"] != "unknown" || errObj["retryable"] != false || errObj["reason"] != "manual_control" {
		t.Fatalf("unexpected error object: %#v", errObj)
	}
}
