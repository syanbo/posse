//go:build darwin

package iossim

import (
	"bytes"
	"testing"
)

func TestSerializeHingePayload(t *testing.T) {
	sim, err := loadSimAPI()
	if err != nil {
		t.Skipf("CoreSimulator unavailable: %v", err)
	}
	b0, err := serializeHingePayload(sim, 0)
	if err != nil {
		t.Fatalf("serializeHingePayload(0): %v", err)
	}
	b90, err := serializeHingePayload(sim, 90)
	if err != nil {
		t.Fatalf("serializeHingePayload(90): %v", err)
	}
	b180, err := serializeHingePayload(sim, 180)
	if err != nil {
		t.Fatalf("serializeHingePayload(180): %v", err)
	}
	if len(b0) < 32 || len(b90) < 32 || len(b180) < 32 {
		t.Fatalf("unexpectedly short IOCFSerialize payload: %d, %d, %d", len(b0), len(b90), len(b180))
	}
	if bytes.Equal(b0, b90) || bytes.Equal(b90, b180) || bytes.Equal(b0, b180) {
		t.Fatalf("expected distinct serialized payloads for 0/90/180 degrees")
	}
}

func TestSerializeOrientationPayload(t *testing.T) {
	sim, err := loadSimAPI()
	if err != nil {
		t.Skipf("CoreSimulator unavailable: %v", err)
	}
	p, err := serializeOrientationPayload(sim, "portrait")
	if err != nil {
		t.Fatalf("serializeOrientationPayload(portrait): %v", err)
	}
	lr, err := serializeOrientationPayload(sim, "landscape-right")
	if err != nil {
		t.Fatalf("serializeOrientationPayload(landscape-right): %v", err)
	}
	if len(p) < 32 || len(lr) < 32 || bytes.Equal(p, lr) {
		t.Fatalf("unexpected orientation payloads: len(p)=%d len(lr)=%d equal=%v", len(p), len(lr), bytes.Equal(p, lr))
	}
}
