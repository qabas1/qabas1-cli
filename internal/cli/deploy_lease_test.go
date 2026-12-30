package cli

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunWithPeriodicLeaseRenewal(t *testing.T) {
	var renewals atomic.Int32
	tick := make(chan struct{}, 8)
	renew := func() {
		renewals.Add(1)
		select {
		case tick <- struct{}{}:
		default:
		}
	}
	runErr := errors.New("deploy failed")

	err := runWithPeriodicLeaseRenewal(time.Millisecond, renew, func() error {
		for i := 0; i < 3; i++ {
			select {
			case <-tick:
			case <-time.After(time.Second):
				t.Fatal("lease was not renewed while deploy was running")
			}
		}
		return runErr
	})
	if !errors.Is(err, runErr) {
		t.Fatalf("got %v, want %v", err, runErr)
	}
	if got := renewals.Load(); got < 4 {
		t.Fatalf("got %d renewals, want initial, periodic, and final renewals", got)
	}
}
