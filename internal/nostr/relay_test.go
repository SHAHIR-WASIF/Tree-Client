package nostr

import (
	"errors"
	"testing"
)

func TestBetterErrPrefersRealFailure(t *testing.T) {
	dead := errors.New("relay not connected")
	reject := errors.New("wss://relay.example: auth-required")
	timeout := errors.New("relays timed out")

	if got := betterErr(nil, reject); got != reject {
		t.Fatalf("betterErr(nil, reject) = %v", got)
	}
	if got := betterErr(dead, reject); got != reject {
		t.Fatalf("betterErr(dead, reject) = %v, want the rejection", got)
	}
	if got := betterErr(reject, dead); got != reject {
		t.Fatalf("betterErr(reject, dead) = %v, want the rejection kept", got)
	}
	if got := betterErr(dead, timeout); got != timeout {
		t.Fatalf("betterErr(dead, timeout) = %v, want the timeout", got)
	}
	if got := betterErr(reject, timeout); got != reject {
		t.Fatalf("betterErr(reject, timeout) = %v, want first kept", got)
	}
	if !isNotConnectedErr(dead) || isNotConnectedErr(reject) || isNotConnectedErr(nil) {
		t.Fatal("isNotConnectedErr misclassified")
	}
}

func TestWaitConnectedEmptyPool(t *testing.T) {
	p := &Pool{}
	if p.WaitConnected(0) {
		t.Fatal("empty pool must report not connected")
	}
}
