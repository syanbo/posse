package desk

import (
	"testing"
	"time"
)

func TestInputOrderDeliversEventMagnifyWithoutBlockingSubsequentInput(t *testing.T) {
	var o InputOrder
	t0 := time.Now()
	events := []Event{
		{Kind: EventMagnify, Seq: 1, Phase: MagnifyPhaseBegin, Delta: 250},
		{Kind: EventDown, Seq: 2, Button: ButtonLeft, X: 32768, Y: 32768},
	}
	plain, err := EncodeInput(events)
	if err != nil {
		t.Fatalf("EncodeInput: %v", err)
	}
	if !InputHasReliable(plain) {
		t.Fatal("InputHasReliable returned false for packet containing EventMagnify")
	}
	onlyMag, err := EncodeInput([]Event{events[0]})
	if err != nil {
		t.Fatalf("EncodeInput magnify: %v", err)
	}
	if !InputHasReliable(onlyMag) {
		t.Fatal("InputHasReliable returned false for magnify-only packet")
	}

	ready, ack := o.Push(events, t0)
	if len(ready) != 2 {
		t.Fatalf("len(ready) = %d, want 2 (got %+v)", len(ready), ready)
	}
	if ready[0].Kind != EventMagnify || ready[1].Kind != EventDown {
		t.Fatalf("unexpected event order: %+v", ready)
	}
	if ack != 2 {
		t.Fatalf("ack = %d, want 2", ack)
	}
}
