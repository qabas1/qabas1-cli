package dr

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/qabas1/qabas1-cli/internal/cluster"
	"github.com/qabas1/qabas1-cli/internal/lease"
	"github.com/qabas1/qabas1-cli/internal/nodeexec"
	"github.com/qabas1/qabas1-cli/internal/nodestack"
	"github.com/qabas1/qabas1-cli/internal/pgctl"
)

const demotionStateScript = "docker exec " + pgctl.Container + " sh -ec 'if test -e " +
	pgctl.DataDir + "/" + pgctl.DemotedMarker + "; then echo demoted; else echo clear; fi'"

// checkLocalWriter permits an expired API lease only when the enrolled identity
// and epoch are unchanged. Local-only mode has no cross-node grant or promotion.
func (e *Engine) checkLocalWriter() error {
	if _, err := e.localWriterRecord(); err != nil {
		return err
	}
	if _, err := os.Stat(e.fenceJournalPath()); !os.IsNotExist(err) {
		if err != nil {
			return fmt.Errorf("check fence journal: %w", err)
		}
		return fmt.Errorf("persistent fence journal requires recovery")
	}
	return nil
}

func (e *Engine) localWriterRecord() (lease.Record, error) {
	var noRecord lease.Record
	c, err := cluster.Load(e.Paths)
	if err != nil {
		return noRecord, err
	}
	if c.Name != e.Cluster.Name || c.Writer != e.Self || c.Epoch != e.Cluster.Epoch ||
		c.Primary() == nil || c.Primary().Name != e.Self || c.LeaseMode != cluster.LeaseModeLocalOnly {
		return noRecord, fmt.Errorf("writer, epoch, or lease mode no longer matches the registry")
	}
	if err := c.ValidateLeaseMode(c.LeaseMode); err != nil {
		return noRecord, err
	}
	layout := e.Layout(e.Self)
	env, err := os.ReadFile(layout.NodeEnvFile())
	if err != nil {
		return noRecord, fmt.Errorf("read enrolled identity: %w", err)
	}
	if nodestack.ParseEnv(env)["QABAS_NODE"] != e.Self {
		return noRecord, fmt.Errorf("enrolled node identity does not match %s", e.Self)
	}
	record, err := lease.ReadFile(layout.WriterFile())
	if err != nil {
		return noRecord, fmt.Errorf("read local writer lease: %w", err)
	}
	if c.Epoch <= 0 || record.WriterNode != e.Self || record.Epoch != c.Epoch {
		return noRecord, fmt.Errorf("local writer lease owner or epoch does not match the registry")
	}
	return record, nil
}

// Retry an inconclusive local probe once inside the renewal budget. A stopped
// container or a successful SQL observation is conclusive, even if unsafe.
func writerStatus(ctx context.Context, x nodeexec.Executor, localOnly bool, res *RenewResult) (pgctl.Status, error) {
	if !localOnly {
		st, _, err := probeWriterStatus(ctx, x)
		return st, err
	}
	first, cancel := context.WithTimeout(ctx, 6*time.Second)
	status, retry, err := probeWriterStatus(first, x)
	cancel()
	if !retry || ctx.Err() != nil {
		return status, err
	}
	res.Warnings = append(res.Warnings, "retrying local writer check: "+err.Error())
	select {
	case <-ctx.Done():
		return pgctl.Status{}, ctx.Err()
	case <-time.After(250 * time.Millisecond):
	}
	status, _, err = probeWriterStatus(ctx, x)
	return status, err
}

func probeWriterStatus(ctx context.Context, x nodeexec.Executor) (status pgctl.Status, retry bool, err error) {
	state, err := postgresContainerState(ctx, x)
	if err != nil {
		return pgctl.Status{}, true, fmt.Errorf("cannot inspect designated writer PostgreSQL container: %w", err)
	}
	if state != "running" {
		return pgctl.Status{}, false, fmt.Errorf("designated writer PostgreSQL container %s; database unavailable", state)
	}
	st, err := pgctl.GetStatus(ctx, x)
	if err != nil {
		return pgctl.Status{}, true, fmt.Errorf("database unreachable: %w", err)
	}
	return st, false, nil
}

// pauseLocalLease gates API writes while leaving service readiness to Compose.
// The next timer invocation can renew following a fresh authority and SQL check.
func (e *Engine) pauseLocalLease(ctx context.Context, res *RenewResult) error {
	if err := e.checkLocalWriter(); err != nil {
		res.Reason += "; local writer authority changed: " + err.Error()
		return e.selfFence(ctx, res)
	}
	ctx, cancel := localCtx(ctx)
	defer cancel()
	return e.WriteLeaseFile(ctx, e.Self, lease.Record{
		WriterNode: e.Self, Epoch: e.Cluster.Epoch, LeaseExpiresAt: e.now(),
	})
}
