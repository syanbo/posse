package rpc

import "testing"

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
