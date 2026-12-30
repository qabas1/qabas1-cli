package dr

import (
	"context"
	"fmt"
	"os"

	"github.com/qabas1/qabas1-cli/internal/cluster"
	"github.com/qabas1/qabas1-cli/internal/lease"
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
