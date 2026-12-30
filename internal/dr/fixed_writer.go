package dr

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/qabas1/qabas1-cli/internal/cluster"
	"github.com/qabas1/qabas1-cli/internal/lease"
	"github.com/qabas1/qabas1-cli/internal/nodeexec"
	"github.com/qabas1/qabas1-cli/internal/nodestack"
	"github.com/qabas1/qabas1-cli/internal/pgctl"
)

func (e *Engine) fixedWriterIdentity() error {
	c, err := cluster.Load(e.Paths)
	if err != nil {
		return err
	}
	if c.FixedWriter == nil || e.Cluster.FixedWriter == nil || c.Name != e.Cluster.Name || *c.FixedWriter != *e.Cluster.FixedWriter {
		return fmt.Errorf("fixed-writer enrollment changed")
	}
	if err := c.VerifyFixedWriterCredential(e.Paths, e.Self); err != nil {
		return err
	}
	layout := e.Layout(e.Self)
	raw, err := os.ReadFile(layout.NodeEnvFile())
	if err != nil {
		return fmt.Errorf("read enrolled node identity: %w", err)
	}
	env := nodestack.ParseEnv(raw)
	if env["QABAS_NODE"] != e.Self || env["QABAS_SITE_ROLE"] != cluster.RolePrimary {
		return fmt.Errorf("installed node identity is not the enrolled primary")
	}
	record, err := lease.ReadFile(layout.WriterFile())
	if err == nil && (record.WriterNode != e.Self || record.Epoch != c.FixedWriter.Epoch) {
		return fmt.Errorf("existing API record conflicts with the fixed-writer enrollment")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read API writer record: %w", err)
	}
	if _, err := os.Lstat(e.fenceJournalPath()); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("an existing writer fence must be resolved before refreshing fixed-writer authority")
	}
	return nil
}

// refreshFixedWriter updates the API readiness mirror of a pre-enrolled writer.
// It never acquires votes or changes PostgreSQL or MinIO on an observation failure.
func (e *Engine) refreshFixedWriter(ctx context.Context, res *RenewResult) error {
	if err := e.fixedWriterIdentity(); err != nil {
		res.Reason = err.Error()
		return err
	}
	x, err := e.Exec(ctx, e.Self)
	if err != nil {
		return err
	}
	st, err := pgctl.GetStatus(ctx, x)
	if err != nil {
		res.Reason = "fixed writer PostgreSQL readiness is unverified"
		return err
	}
	marker, err := nodeexec.Output(ctx, x, demotionStateScript)
	if err != nil || marker != "clear" || st.InRecovery || st.TxReadOnly || st.EffectiveReadOnly ||
		st.SystemID != e.Cluster.FixedWriter.SystemIdentifier {
		res.Reason = "fixed writer PostgreSQL identity or writable role is unverified"
		return fmt.Errorf("%s", res.Reason)
	}
	if err := e.fixedWriterIdentity(); err != nil {
		res.Reason = err.Error()
		return err
	}
	now := e.now()
	record := lease.Record{WriterNode: e.Self, Epoch: e.Cluster.FixedWriter.Epoch, RenewedAt: now, LeaseExpiresAt: now.Add(e.ttl())}
	if err := e.writeLeaseRecord(ctx, e.Self, record); err != nil {
		return err
	}
	res.Record, res.LeaseExpiresAt = record, record.LeaseExpiresAt
	res.Outcome = lease.Outcome{Granted: true, LocalOnly: true}
	res.Renewed = true
	return nil
}
