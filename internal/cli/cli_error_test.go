package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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

func TestEnvFailTimeoutExitCodeConsistent(t *testing.T) {
	cases := []struct {
		name           string
		err            error
		wantCode       int
		wantErrCode    string
		wantHasCursor  bool
		wantSilentJSON bool
	}{
		{
			name:          "direct_timeout",
			err:           &rpc.Error{Code: rpc.CodeTimeout, Message: "timed out", Data: json.RawMessage(`{"cursor":{"msgSeq":2}}`)},
			wantCode:      3,
			wantErrCode:   rpc.CodeTimeout,
			wantHasCursor: true,
		},
		{
			name:        "wrapped_timeout",
			err:         fmt.Errorf("wait failed: %w", rpc.Errorf(rpc.CodeTimeout, "timed out after 1s")),
			wantCode:    3,
			wantErrCode: rpc.CodeTimeout,
		},
		{
			name:        "non_timeout_rpc",
			err:         rpc.Errorf(rpc.CodeBadRequest, "bad arg"),
			wantCode:    1,
			wantErrCode: rpc.CodeBadRequest,
		},
		{
			name:        "plain_error",
			err:         errors.New("boom"),
			wantCode:    1,
			wantErrCode: "error",
		},
		{
			name:        "exit_code_error_non_silent",
			err:         &exitCodeError{code: 124, err: errors.New("sandbox timed out")},
			wantCode:    124,
			wantErrCode: "error",
		},
		{
			name:           "exit_code_error_silent",
			err:            &exitCodeError{code: 7, silent: true},
			wantCode:       7,
			wantSilentJSON: true,
		},
	}
	for _, tc := range cases {
		for _, asJSON := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s_json=%v", tc.name, asJSON), func(t *testing.T) {
				var out, errOut bytes.Buffer
				e := &env{json: asJSON, out: &out, errOut: &errOut}
				if got := e.fail(tc.err); got != tc.wantCode {
					t.Fatalf("e.fail(json=%v) = %d, want %d (out=%q err=%q)", asJSON, got, tc.wantCode, out.String(), errOut.String())
				}
				if tc.wantSilentJSON {
					if out.Len() != 0 || errOut.Len() != 0 {
						t.Fatalf("silent exitCodeError wrote output: out=%q err=%q", out.String(), errOut.String())
					}
					return
				}
				if asJSON {
					var envMap map[string]any
					if err := json.Unmarshal(out.Bytes(), &envMap); err != nil {
						t.Fatalf("invalid json output %q: %v", out.String(), err)
					}
					if envMap["ok"] != false {
						t.Fatalf("expected ok=false, got %v", envMap["ok"])
					}
					errObj, _ := envMap["error"].(map[string]any)
					if errObj["code"] != tc.wantErrCode {
						t.Fatalf("error.code = %v, want %q", errObj["code"], tc.wantErrCode)
					}
					if tc.wantHasCursor {
						dataObj, _ := errObj["data"].(map[string]any)
						cursorObj, _ := dataObj["cursor"].(map[string]any)
						if cursorObj["msgSeq"] != float64(2) {
							t.Fatalf("expected preserved cursor.msgSeq=2 in timeout data, got %#v", errObj["data"])
						}
					}
				}
			})
		}
	}
}
