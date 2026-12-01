package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"os"
	"slices"
	"time"
	"unicode/utf8"

	"posse/internal/daemon"
	"posse/internal/rpc"
)

type androidMCPServer struct {
	env                 *env
	workspace, terminal string
	protocol            string
}

func cmdAndroidMCP(e *env, args []string) error {
	if len(args) != 0 {
		return errors.New("usage: posse android mcp")
	}
	s := androidMCPServer{env: e, workspace: os.Getenv("POSSE_WORKSPACE_ID"), terminal: caller()}
	if s.workspace == "" || s.terminal == "" {
		return errors.New("run posse android mcp from a Posse terminal and pass POSSE_WORKSPACE_ID and POSSE_TERMINAL_ID to the MCP process")
	}
	return s.serve(os.Stdin, e.out)
}

type androidMCPRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (s *androidMCPServer) serve(in io.Reader, out io.Writer) error {
	scan := bufio.NewScanner(in)
	scan.Buffer(make([]byte, 4096), 256<<10)
	enc := json.NewEncoder(out)
	for scan.Scan() {
		var req androidMCPRequest
		var result any
		var failure *mcpError
		line := bytes.TrimSpace(scan.Bytes())
		if len(line) == 0 {
			continue
		}
		switch {
		case !utf8.Valid(line) || !json.Valid(line):
			failure = &mcpError{-32700, "invalid JSON"}
		case json.Unmarshal(line, &req) != nil || req.JSONRPC != "2.0" || req.Method == "":
			failure = &mcpError{-32600, "invalid JSON-RPC request"}
		case req.ID == nil:
			continue // 通知没有回执，stdout 只承载协议。
		default:
			var id int64
			if req.ID[0] != '"' && (req.ID[0] == 'n' || json.Unmarshal(req.ID, &id) != nil) {
				req.ID = nil
				failure = &mcpError{-32600, "invalid JSON-RPC request id"}
			} else {
				result, failure = s.handle(req)
			}
		}
		response := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if failure != nil {
			response["error"] = failure
		} else {
			response["result"] = result
		}
		if err := enc.Encode(response); err != nil {
			return err
		}
	}
	return scan.Err()
}

func (s *androidMCPServer) handle(req androidMCPRequest) (any, *mcpError) {
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(req.Params, &params) != nil || params.ProtocolVersion == "" {
			return nil, &mcpError{-32602, "missing protocolVersion"}
		}
		switch params.ProtocolVersion {
		case "2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25":
		default:
			params.ProtocolVersion = "2025-11-25"
		}
		s.protocol = params.ProtocolVersion
		return map[string]any{
			"protocolVersion": params.ProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]string{"name": "posse-android", "version": daemon.Version},
		}, nil
	case "ping":
		return map[string]any{}, nil
	}
	if s.protocol == "" {
		return nil, &mcpError{-32002, "initialize the MCP connection first"}
	}
	switch req.Method {
	case "tools/list":
		var list []map[string]any
		for _, tool := range androidMCPTools {
			list = append(list, tool.definition())
		}
		return map[string]any{"tools": list}, nil
	case "tools/call":
		var p struct {
			Name      string                     `json:"name"`
			Arguments map[string]json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			return nil, &mcpError{-32602, "invalid tool parameters"}
		}
		for _, tool := range androidMCPTools {
			if tool.name == p.Name {
				args, err := tool.arguments(p.Arguments)
				if err != nil {
					return androidMCPFailure(err), nil
				}
				args["workspace"], args["terminal"], args["action"] = s.workspace, s.terminal, tool.name
				r, err := s.call(args)
				if err != nil {
					return androidMCPFailure(err), nil
				}
				return r, nil
			}
		}
		return nil, &mcpError{-32602, "unknown Android tool"}
	default:
		return nil, &mcpError{-32601, "method not found"}
	}
}

func androidMCPFailure(err error) any {
	return map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": err.Error()}}}
}

func (s *androidMCPServer) call(args map[string]any) (any, error) {
	var r struct {
		OK            bool   `json:"ok"`
		Data          []byte `json:"data"`
		MimeType      string `json:"mimeType"`
		Width, Height int
		Generation    uint64
	}
	if err := s.env.callApp(8*time.Second, "android.agent", args, &r); err != nil {
		var re *rpc.Error
		if errors.As(err, &re) {
			switch re.Code {
			case codeNoWindow:
				return nil, errors.New("open the Posse window with this terminal's Android device")
			case rpc.CodeTimeout:
				return nil, errors.New("Android did not confirm this request in time; check the device before repeating an action")
			}
		}
		return nil, err
	}
	if args["action"] != "screenshot" {
		if !r.OK {
			return nil, errors.New("Android did not acknowledge this action")
		}
		return map[string]any{"content": []map[string]string{{"type": "text", "text": "Action delivered. Take a screenshot to check the result."}}}, nil
	}
	if r.MimeType != "image/jpeg" || len(r.Data) == 0 || len(r.Data) > 12<<20 || r.Generation < 1 {
		return nil, errors.New("invalid Android screenshot reply")
	}
	size, err := jpeg.DecodeConfig(bytes.NewReader(r.Data))
	if err != nil || size.Width != r.Width || size.Height != r.Height || r.Width > 8192 || r.Height > 8192 {
		return nil, errors.New("invalid Android screenshot dimensions")
	}
	meta := map[string]any{"width": r.Width, "height": r.Height, "generation": r.Generation}
	desc, _ := json.Marshal(meta)
	result := map[string]any{"content": []map[string]any{
		{"type": "text", "text": string(desc)}, {"type": "image", "data": r.Data, "mimeType": r.MimeType},
	}}
	if s.protocol >= "2025-06-18" {
		result["structuredContent"] = meta
	}
	return result, nil
}

type androidMCPTool struct {
	name, description  string
	required, optional []string
}

var androidMCPKeys = []string{"back", "home", "recent", "enter", "dpadUp", "dpadDown", "dpadLeft", "dpadRight", "wake"}

var androidMCPTools = []androidMCPTool{
	{"screenshot", "See the device bound to this Posse terminal. Use the image's pixel coordinates, width, height and generation for touch actions.", []string{}, nil},
	{"tap", "Tap one pixel on the observed screen. (0,0) is its top-left corner.", []string{"x", "y", "width", "height", "generation"}, nil},
	{"swipe", "Drag from (x,y) to (endX,endY) on the observed screen.", []string{"x", "y", "endX", "endY", "width", "height", "generation"}, []string{"durationMs"}},
	{"key", "Send an Android navigation key or wake the device.", []string{"key"}, nil},
	{"paste", "Paste the supplied text into the device's focused text field.", []string{"text"}, nil},
}

func androidArgumentSchema(name string) map[string]any {
	switch name {
	case "text":
		return map[string]any{"type": "string", "minLength": 1, "description": "UTF-8, up to 32768 bytes."}
	case "key":
		return map[string]any{"type": "string", "enum": androidMCPKeys}
	}
	minimum, maximum := androidIntegerRange(name)
	schema := map[string]any{"type": "integer", "minimum": minimum}
	if maximum > 0 {
		schema["maximum"] = maximum
	}
	if name == "durationMs" {
		schema["default"] = 300
	}
	return schema
}

func androidIntegerRange(name string) (int, int) {
	switch name {
	case "durationMs":
		return 50, 3000
	case "width", "height":
		return 1, 8192
	case "generation":
		return 1, 0
	default:
		return 0, 8191
	}
}

func (t androidMCPTool) definition() map[string]any {
	props := make(map[string]any)
	for _, key := range slices.Concat(t.required, t.optional) {
		props[key] = androidArgumentSchema(key)
	}
	return map[string]any{"name": t.name, "description": t.description, "inputSchema": map[string]any{
		"type": "object", "properties": props, "required": t.required, "additionalProperties": false,
	}}
}

func (t androidMCPTool) arguments(raw map[string]json.RawMessage) (map[string]any, error) {
	out := make(map[string]any)
	for _, key := range t.required {
		if _, ok := raw[key]; !ok {
			return nil, fmt.Errorf("missing Android tool argument %q", key)
		}
	}
	for k, v := range raw {
		if !slices.Contains(t.required, k) && !slices.Contains(t.optional, k) {
			return nil, fmt.Errorf("unknown Android tool argument %q", k)
		}
		if k == "key" || k == "text" {
			var value string
			if json.Unmarshal(v, &value) != nil || value == "" || len(value) > 32768 || (k == "key" && !slices.Contains(androidMCPKeys, value)) {
				return nil, fmt.Errorf("invalid Android %s", k)
			}
			out[k] = value
			continue
		}
		var value *int
		minimum, maximum := androidIntegerRange(k)
		if json.Unmarshal(v, &value) != nil || value == nil || *value < minimum || (maximum > 0 && *value > maximum) {
			return nil, fmt.Errorf("invalid Android %s", k)
		}
		out[k] = *value
	}
	if t.name == "swipe" && out["durationMs"] == nil {
		out["durationMs"] = 300
	}
	for _, pair := range [][2]string{{"x", "width"}, {"y", "height"}, {"endX", "width"}, {"endY", "height"}} {
		if value, ok := out[pair[0]].(int); ok && value >= out[pair[1]].(int) {
			return nil, fmt.Errorf("Android %s is outside the screenshot", pair[0])
		}
	}
	return out, nil
}
