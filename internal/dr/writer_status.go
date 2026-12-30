package dr

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/qabas1/qabas1-cli/internal/lease"
	"github.com/qabas1/qabas1-cli/internal/nodeexec"
)

// WriterStatus reports independent observations. A nil SQLReady means the
// result was inconclusive, such as when the executor lacked Docker access.
type WriterStatus struct {
	State      string        `json:"state"`
	Container  string        `json:"postgresContainer"`
	SQLReady   *bool         `json:"sqlReady"`
	Authority  string        `json:"authority"`
	LocalLease *lease.Record `json:"localLease,omitempty"`
	MinIO      string        `json:"minioHealth"`
}

func (e *Engine) observeWriter(ctx context.Context, f Facts) WriterStatus {
	s := WriterStatus{State: "UNKNOWN", Container: "unknown", Authority: "unknown", MinIO: "unknown"}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	x, err := e.Exec(ctx, f.Writer)
	if err != nil {
		return s
	}
	if state, err := postgresContainerState(ctx, x); err == nil {
		s.Container = state
	}
	if health, err := nodeexec.Output(ctx, x, "docker inspect -f '{{if .State.Running}}{{if .State.Health}}{{.State.Health.Status}}{{else}}unknown{{end}}{{else}}{{.State.Status}}{{end}}' qabas1-minio"); err == nil && strings.TrimSpace(health) != "" {
		s.MinIO = strings.TrimSpace(health)
	}
	recordText, err := nodeexec.Output(ctx, x, "cat -- "+nodeexec.Quote(e.Layout(f.Writer).WriterFile()))
	var record lease.Record
	if err == nil && json.Unmarshal([]byte(recordText), &record) == nil && !record.Empty() {
		s.LocalLease = &record
		s.Authority = e.writerAuthority(f, record)
	}
	for _, n := range f.Nodes {
		if n.Name != f.Writer {
			continue
		}
		switch {
		case s.Container == "exited" || s.Container == "dead":
			ready := false
			s.SQLReady, s.State = &ready, "STOPPED"
		case n.Postgres == nil && (s.Container == "created" || s.Container == "restarting" ||
			(s.Container == "running" && strings.Contains(n.Error, "the database system is starting up"))):
			ready := false
			s.SQLReady, s.State = &ready, "STARTING"
		case n.Postgres != nil:
			ready := true
			s.SQLReady = &ready
			switch {
			case n.Postgres.InRecovery:
				s.State = "RECOVERY"
			case n.Postgres.TxReadOnly || n.Postgres.EffectiveReadOnly:
				s.State = "READ_ONLY"
			case s.Authority != "valid":
				s.State = "AUTHORITY_UNKNOWN"
			case s.Container == "running":
				s.State = "WRITABLE"
			}
		}
		break
	}
	return s
}

func (e *Engine) writerAuthority(f Facts, local lease.Record) string {
	if e.Cluster.Writer != f.Writer || local.WriterNode != f.Writer || local.Epoch != f.Epoch {
		return "mismatch"
	}
	now := e.now()
	if !local.Valid(now) {
		return "expired"
	}
	if f.FixedWriter != "" {
		if e.Self == f.FixedWriter && e.fixedWriterIdentity() == nil {
			for _, n := range f.Nodes {
				if n.Name == f.FixedWriter && n.Postgres != nil && n.Postgres.SystemID == e.Cluster.FixedWriter.SystemIdentifier {
					return "valid"
				}
			}
		}
		return "unknown"
	}
	if err := e.Cluster.ValidateLeaseMode(f.LeaseMode); err != nil {
		return "unknown"
	}
	if f.LeaseLocalOnly {
		return "valid"
	}
	matching := 0
	for _, v := range f.LeaseVotes {
		if v.Error != "" {
			continue
		}
		r := v.Stored
		if r.Epoch > f.Epoch || (r.Epoch == f.Epoch && !r.Empty() && r.WriterNode != f.Writer) {
			return "mismatch"
		}
		if r.Epoch == f.Epoch && r.WriterNode == f.Writer && r.Valid(now) {
			matching++
		}
	}
	if len(f.LeaseVotes) >= 3 && matching >= lease.Quorum(len(f.LeaseVotes)) {
		return "valid"
	}
	return "unknown"
}
