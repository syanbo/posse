package rpc

import (
	"encoding/json"
	"testing"
)

func TestTurnSnapshotDesktopMethodWhitelist(t *testing.T) {
	if write, ok := DesktopMethod("terminal.turnSnapshots"); !ok || write {
		t.Fatalf("DesktopMethod(terminal.turnSnapshots) = (write=%v, ok=%v), want (false, true)", write, ok)
	}
	for _, method := range []string{"terminal.turnUndo", "terminal.turnRedo"} {
		if write, ok := DesktopMethod(method); !ok || !write {
			t.Fatalf("DesktopMethod(%s) = (write=%v, ok=%v), want (true, true)", method, write, ok)
		}
	}
}

func TestTurnSnapshotConflictDataRoundTrip(t *testing.T) {
	in := TurnSnapshotConflictData{
		Files: []TurnSnapshotFile{
			{Path: "cmd/main.go", Status: "M"},
			{Path: "README.md", Status: "A"},
		},
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out TurnSnapshotConflictData
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Files) != 2 || out.Files[0].Path != "cmd/main.go" || out.Files[1].Status != "A" {
		t.Fatalf("unexpected roundtrip result: %+v", out)
	}
}
