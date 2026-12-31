package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/qabas1/qabas1-cli/internal/cluster"
)

const localLeaseRenewInterval = 20 * time.Second

// Only use for operations that preserve writer authority. Restore, demotion
// and writer transitions must continue to exclude renewal.
func (e *env) withRenewingLock(run func() error) error {
	if e.flags.DryRun {
		return run()
	}
	return e.withLock(func() error {
		return withLocalWriterLeaseRenewal(e, run)
	})
}

// The caller owns the operations lock, so maintain the local-only lease in-process.
func withLocalWriterLeaseRenewal(e *env, run func() error) error {
	c, err := cluster.Load(e.Paths)
	if errors.Is(err, cluster.ErrNotFound) {
		return run()
	}
	if err != nil {
		return fmt.Errorf("load cluster for writer lease renewal: %w", err)
	}
	if c.LeaseMode != cluster.LeaseModeLocalOnly || e.selfName(c) != c.Writer {
		return run()
	}

	renewal, err := e.newDREngine(c, engineOpts{offline: true})
	if err != nil {
		return fmt.Errorf("prepare local writer lease renewal: %w", err)
	}
	defer renewal.Close()

	renew := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := renewal.Renew(ctx)
		if err != nil {
			e.Out.Warnf("writer lease renewal failed: %v\n", err)
			return
		}
		if !res.Renewed {
			e.Out.Warnf("writer lease was not renewed: %s\n", res.Reason)
		}
	}
	return runWithPeriodicLeaseRenewal(localLeaseRenewInterval, renew, run)
}

func runWithPeriodicLeaseRenewal(interval time.Duration, renew func(), run func() error) error {
	renew()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				renew()
			}
		}
	}()
	defer func() {
		cancel()
		<-done
		renew()
	}()
	return run()
}
