package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"net"
	"slices"
	"strings"
	"testing"

	"posse/internal/rpc"
)

func TestAndroidMCPStdio(t *testing.T) {
	e := webEnv(t)
	ln, err := net.Listen("unix", rpc.AppCtlSocket(e.home))
	if err != nil {
		t.Fatal(err)
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 3, 2)), nil); err != nil {
		t.Fatal(err)
	}
	calls := make(chan string, 8)
	app := rpc.NewServer()
	app.Handle("android.agent", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if p["workspace"] != "w_test" || p["terminal"] != "t_test" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "wrong binding")
		}
		action, _ := p["action"].(string)
		calls <- action
		if action == "screenshot" {
			return map[string]any{"width": 3, "height": 2, "generation": 9, "mimeType": "image/jpeg", "data": jpg.Bytes()}, nil
		}
		if p["generation"] != float64(9) {
			return nil, rpc.Errorf(rpc.CodeConflict, "device rotated")
		}
		if p["x"] != float64(0) || p["y"] != float64(0) || p["width"] != float64(3) || p["height"] != float64(2) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "incomplete coordinates")
		}
		return map[string]bool{"ok": true}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go app.Serve(ctx, ln)
	s := androidMCPServer{env: e, workspace: "w_test", terminal: "t_test"}
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":0,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":"start","method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"screenshot","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"tap","arguments":{"width":3,"height":2,"generation":9,"x":0,"y":0}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"tap","arguments":{"width":3,"height":2,"generation":8,"x":0,"y":0}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"key","arguments":{"key":"home","terminal":"t_other"}}}`,
	}, "\n")
	var buf bytes.Buffer
	if err := s.serve(strings.NewReader(input), &buf); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 7 || !strings.Contains(lines[0], `"code":-32002`) || !strings.Contains(lines[1], `"id":"start"`) || !strings.Contains(lines[1], `"protocolVersion":"2025-06-18"`) {
		t.Fatalf("handshake: %v", lines)
	}
	var listed struct {
		Result struct {
			Tools []struct {
				Name        string
				InputSchema struct{ Required []string }
			}
		}
	}
	if err := json.Unmarshal([]byte(lines[2]), &listed); err != nil || len(listed.Result.Tools) != 5 || !slices.Contains(listed.Result.Tools[1].InputSchema.Required, "generation") {
		t.Fatalf("tools: %s", lines[2])
	}
	if !strings.Contains(lines[3], `"type":"image"`) || !strings.Contains(lines[3], `"structuredContent":{"generation":9,"height":2,"width":3}`) || !strings.Contains(lines[4], "Action delivered") || !strings.Contains(lines[5], `"isError":true`) || !strings.Contains(lines[5], "device rotated") || !strings.Contains(lines[6], "unknown Android tool argument") {
		t.Fatalf("tool results: %v", lines[3:])
	}
	if len(calls) != 3 || <-calls != "screenshot" || <-calls != "tap" || <-calls != "tap" {
		t.Fatal("unexpected window calls")
	}
}

func TestAndroidMCPRequiredTerminal(t *testing.T) {
	e := webEnv(t)
	for _, pair := range [][2]string{{"", "t_test"}, {"w_test", ""}} {
		t.Setenv("POSSE_WORKSPACE_ID", pair[0])
		t.Setenv("POSSE_TERMINAL_ID", pair[1])
		if err := cmdAndroidMCP(e, nil); err == nil || !strings.Contains(err.Error(), "Posse terminal") {
			t.Fatalf("missing binding: %v", err)
		}
	}
}

func TestAndroidMCPToolArguments(t *testing.T) {
	byName := make(map[string]androidMCPTool)
	for _, tool := range androidMCPTools {
		byName[tool.name] = tool
	}
	for _, tc := range []struct {
		name, args string
		ok         bool
	}{
		{"screenshot", `{}`, true},
		{"screenshot", `{"workspace":"w_other"}`, false},
		{"tap", `{"width":3,"height":2,"x":1,"y":1}`, false},
		{"tap", `{"width":3,"height":2,"x":1,"y":2,"generation":1}`, false},
		{"tap", `{"width":3,"height":2,"x":null,"y":0,"generation":1}`, false},
		{"tap", `{"width":"3","height":2,"x":1,"y":0,"generation":1}`, false},
		{"swipe", `{"width":3,"height":2,"x":1,"y":0,"endX":2,"endY":1,"generation":1}`, true},
		{"swipe", `{"width":3,"height":2,"x":1,"y":0,"endX":2,"endY":1,"generation":1,"durationMs":1}`, false},
		{"key", `{"key":"home"}`, true},
		{"key", `{"key":""}`, false},
		{"paste", `{"text":"hello ☀"}`, true},
		{"paste", `{"text":null}`, false},
	} {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(tc.args), &raw); err != nil {
			t.Fatal(err)
		}
		got, err := byName[tc.name].arguments(raw)
		if (err == nil) != tc.ok {
			t.Errorf("%s %s: %v", tc.name, tc.args, err)
		}
		if tc.ok && tc.name == "swipe" && got["durationMs"] != 300 {
			t.Errorf("swipe duration: %v", got)
		}
	}
}

func TestAndroidMCPIgnoresBlankLines(t *testing.T) {
	srv := &androidMCPServer{env: webEnv(t), workspace: "w_test", terminal: "t_test"}
	var out bytes.Buffer
	if err := srv.serve(strings.NewReader("\n   \n{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\"}\n\n"), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `"result":{}`) {
		t.Fatalf("unexpected responses for blank lines: %v", lines)
	}
}
