package dr

import (
	"context"
	"fmt"
	"time"

	"github.com/qabas1/qabas1-cli/internal/nodeexec"
	"github.com/qabas1/qabas1-cli/internal/pgctl"
)

// StrictPromotionEvidence records observations for an isolated drill. No
// connectivity, SQL setting or replication row by itself authorizes promotion.
type StrictPromotionEvidence struct {
	State                string                 `json:"state"`
	DurabilityVerifier   bool                   `json:"durabilityVerifierConfigured"`
	PostgreSQL           *PostgreSQLObservation `json:"postgresql,omitempty"`
	PostgreSQLError      string                 `json:"postgresqlError,omitempty"`
	ObjectAcknowledgment string                 `json:"objectAcknowledgment"`
	OldWriterFencing     string                 `json:"oldWriterFencing"`
}

type PostgreSQLObservation struct {
	FSync                   string                 `json:"fsync"`
	SynchronousCommit       string                 `json:"synchronousCommit"`
	SynchronousStandbyNames string                 `json:"synchronousStandbyNames"`
	Replication             []pgctl.ReplicationRow `json:"replication"`
}

func (e *Engine) observeStrictPromotion(ctx context.Context, x nodeexec.Executor) StrictPromotionEvidence {
	evidence := StrictPromotionEvidence{
		State:                "UNAVAILABLE",
		DurabilityVerifier:   e.DurabilityProof != nil,
		ObjectAcknowledgment: "UNVERIFIED",
		OldWriterFencing:     "UNVERIFIED",
	}
	if evidence.DurabilityVerifier {
		evidence.State = "REQUIRES_OPERATION_PROOF"
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	rows, err := pgctl.Query(ctx, x, `SELECT current_setting('fsync'), current_setting('synchronous_commit'), current_setting('synchronous_standby_names');`)
	if err == nil && (len(rows) != 1 || len(rows[0]) != 3 || (rows[0][0] != "on" && rows[0][0] != "off")) {
		err = fmt.Errorf("unexpected PostgreSQL durability settings response")
	}
	if err != nil {
		evidence.PostgreSQLError = err.Error()
		return evidence
	}
	r := rows[0]
	evidence.PostgreSQL = &PostgreSQLObservation{FSync: r[0], SynchronousCommit: r[1], SynchronousStandbyNames: r[2]}
	evidence.PostgreSQL.Replication, err = pgctl.Replication(ctx, x)
	if err != nil {
		evidence.PostgreSQLError = err.Error()
	}
	return evidence
}
