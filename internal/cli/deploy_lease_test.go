package cli

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qabas1/qabas1-cli/internal/lock"
)

func TestRenewalLockWaitsForShortOperation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "qabas.lock")
	held, err := lock.Acquire(path, lock.Info{Command: "qabas replica rm"})
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	time.AfterFunc(150*time.Millisecond, func() { released <- held.Release() })
	l, err := acquireRenewalLock(context.Background(), path)
	if releaseErr := <-released; releaseErr != nil {
		t.Fatal(releaseErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
}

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
