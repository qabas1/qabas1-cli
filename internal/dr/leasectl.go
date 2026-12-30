package dr

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/qabas1/qabas1-cli/internal/cluster"
	"github.com/qabas1/qabas1-cli/internal/lease"
	"github.com/qabas1/qabas1-cli/internal/nodeexec"
	"github.com/qabas1/qabas1-cli/internal/nodestack"
	"github.com/qabas1/qabas1-cli/internal/pgctl"
	"github.com/qabas1/qabas1-cli/internal/replica"
)

// RenewResult reports one lease renewal round.
type RenewResult struct {
	Renewed        bool          `json:"renewed"`
	Fenced         bool          `json:"fenced"`
	FenceAttempted bool          `json:"fenceAttempted"`
	Reason         string        `json:"reason,omitempty"`
	Duration       time.Duration `json:"duration"`
	LeaseExpiresAt time.Time     `json:"leaseExpiresAt,omitempty"`
	Record         lease.Record  `json:"record"`
	Outcome        lease.Outcome `json:"outcome"`
	Warnings       []string      `json:"warnings,omitempty"`
}

func (e *Engine) ttl() time.Duration {
	if e.Cluster.LeaseTTLSec > 0 {
		return time.Duration(e.Cluster.LeaseTTLSec) * time.Second
	}
	return 60 * time.Second
}

// WriteLeaseFile writes writer.json on a node.
func (e *Engine) WriteLeaseFile(ctx context.Context, node string, r lease.Record) error {
	if e.Cluster.LeaseMode == cluster.LeaseModeFixedWriter {
		return fmt.Errorf("fixed-writer API records are written only by the enrolled writer observation")
	}
	return e.writeLeaseRecord(ctx, node, r)
}

func (e *Engine) writeLeaseRecord(ctx context.Context, node string, r lease.Record) error {
	x, err := e.Exec(ctx, node)
	if err != nil {
		return err
	}
	return nodeexec.WriteFile(ctx, x, e.Layout(node).WriterFile(), lease.Render(r), 0o644)
}

// Renew is run by the lease timer on the writer. Both modes require a registered
// writer and an active writable database. Strict mode also verifies promotable peers,
// durability, and witness quorum. Unsafe states trigger local data-service fencing.
func (e *Engine) Renew(ctx context.Context) (res RenewResult, err error) {
	started := time.Now()
	defer func() { res.Duration = time.Since(started) }()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if e.Cluster.LeaseMode == cluster.LeaseModeFixedWriter {
		err := e.refreshFixedWriter(ctx, &res)
		return res, err
	}
	if e.Cluster.Writer != e.Self {
		res.Reason = fmt.Sprintf("%s is not the registered writer (%s): self-fencing", e.Self, e.Cluster.Writer)
		return res, e.selfFence(ctx, &res)
	}
	if err := e.Cluster.ValidateLeaseMode(e.Cluster.LeaseMode); err != nil {
		res.Reason = "lease policy invalid: " + err.Error()
		return res, e.selfFence(ctx, &res)
	}
	x, err := e.Exec(ctx, e.Self)
	if err != nil {
		return res, err
	}
	localOnly := e.Cluster.LeaseMode == cluster.LeaseModeLocalOnly
	if localOnly {
		if err := e.checkLocalWriter(); err != nil {
			res.Reason = "local writer authority unverified: " + err.Error()
			return res, e.selfFence(ctx, &res)
		}
	} else if _, err := os.Stat(e.fenceJournalPath()); !os.IsNotExist(err) {
		res.Reason = "cannot establish absence of a persistent writer fence"
		return res, e.selfFence(ctx, &res)
	}
	containerState, inspectErr := postgresContainerState(ctx, x)
	if inspectErr != nil {
		res.Reason = "cannot inspect designated writer PostgreSQL container: " + inspectErr.Error()
		if localOnly {
			return res, e.pauseLocalLease(ctx, &res)
		}
		return res, e.selfFence(ctx, &res)
	}
	if containerState != "running" {
		res.Reason = "designated writer PostgreSQL container " + containerState + "; database unavailable"
		if localOnly {
			return res, e.pauseLocalLease(ctx, &res)
		}
		return res, e.selfFence(ctx, &res)
	}
	st, err := pgctl.GetStatus(ctx, x)
	if err != nil {
		res.Reason = "database unreachable: " + err.Error()
		if localOnly {
			return res, e.pauseLocalLease(ctx, &res)
		}
		return res, e.selfFence(ctx, &res)
	}
	if st.InRecovery {
		res.Reason = "registered writer database is in recovery: self-fencing"
		return res, e.selfFence(ctx, &res)
	}
	if localOnly {
		marker, err := nodeexec.Output(ctx, x, demotionStateScript)
		if err != nil || (marker != "clear" && marker != "demoted") {
			res.Reason = "cannot verify PostgreSQL demotion marker"
			return res, e.pauseLocalLease(ctx, &res)
		}
		if marker == "demoted" {
			res.Reason = "PostgreSQL has an explicit demotion marker"
			return res, e.selfFence(ctx, &res)
		}
	}
	if st.TxReadOnly || st.EffectiveReadOnly {
		res.Reason = "database reports read-only; manual recovery is required"
		if localOnly {
			return res, e.pauseLocalLease(ctx, &res)
		}
		return res, e.selfFence(ctx, &res)
	}
	if e.Cluster.LeaseMode == cluster.LeaseModeStrict && len(e.Witnesses) < 3 {
		res.Reason = "strict DR requires at least three independent lease witnesses; refusing renewal"
		return res, e.selfFence(ctx, &res)
	}
	if e.Cluster.LeaseMode == cluster.LeaseModeStrict {
		if err := e.requireDurabilityProof(ctx, e.Self); err != nil {
			res.Reason = "strict DR durability proof unavailable: " + err.Error()
			return res, e.selfFence(ctx, &res)
		}
		other, warnings := e.otherWriter(ctx, st.SystemID)
		res.Warnings = warnings
		if other != "" {
			res.Reason = fmt.Sprintf("another writable node detected (%s): self-fencing", other)
			return res, e.selfFence(ctx, &res)
		}
		if len(warnings) > 0 {
			res.Reason = "promotable peer state unknown; refusing renewal: " + strings.Join(warnings, "; ")
			return res, e.selfFence(ctx, &res)
		}
	}
	now := e.now()
	res.Record = lease.Record{WriterNode: e.Self, Epoch: e.Cluster.Epoch, LeaseExpiresAt: now.Add(e.ttl()), RenewedAt: now}
	if e.Cluster.LeaseMode == cluster.LeaseModeStrict {
		res.Outcome = lease.Acquire(ctx, e.Witnesses, res.Record)
		if !res.Outcome.Granted {
			for _, v := range res.Outcome.Votes {
				if v.Error == "" && v.Stored.Epoch > e.Cluster.Epoch {
					res.Reason = fmt.Sprintf("witness %s holds newer epoch %d for %s: self-fencing", v.Witness, v.Stored.Epoch, v.Stored.WriterNode)
					return res, e.selfFence(ctx, &res)
				}
			}
			res.Reason = fmt.Sprintf("witness quorum not reached (%d/%d); self-fencing", res.Outcome.Accepted, res.Outcome.Needed)
			return res, e.selfFence(ctx, &res)
		}
	} else {
		if err := e.checkLocalWriter(); err != nil {
			res.Reason = "local writer authority changed before renewal: " + err.Error()
			return res, e.selfFence(ctx, &res)
		}
		if ctx.Err() != nil {
			res.Reason = "local writer probe budget expired before renewal"
			return res, e.pauseLocalLease(ctx, &res)
		}
		res.Outcome = lease.Outcome{Granted: true, LocalOnly: true}
	}
	wctx, cancel := localCtx(ctx)
	defer cancel()
	if err := e.WriteLeaseFile(wctx, e.Self, res.Record); err != nil {
		if localOnly {
			res.Reason = "could not persist renewed local lease"
			return res, errors.Join(fmt.Errorf("write writer.json: %w", err), e.pauseLocalLease(ctx, &res))
		}
		res.Reason = "could not persist renewed writer lease: self-fencing"
		return res, errors.Join(fmt.Errorf("write writer.json: %w", err), e.selfFence(ctx, &res))
	}
	res.Renewed = true
	res.LeaseExpiresAt = res.Record.LeaseExpiresAt
	return res, nil
}

// localWriteTimeout bounds local writes (writer.json, fencing) independently of the
// caller's deadline, which peer probes or witnesses may have used up.
var localWriteTimeout = 5 * time.Second

func localCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), localWriteTimeout)
}

func (e *Engine) selfFence(ctx context.Context, res *RenewResult) error {
	res.FenceAttempted = true
	ctx, cancel := localCtx(ctx)
	defer cancel()
	x, err := e.Exec(ctx, e.Self)
	if err != nil {
		return err
	}
	var problems []error
	journal, journalErr := e.loadFenceJournal(res.Reason)
	if journalErr != nil {
		problems = append(problems, fmt.Errorf("open fence journal: %w", journalErr))
	}
	record := func() bool {
		if journalErr != nil {
			return false
		}
		if err := e.saveFenceJournal(journal); err != nil {
			problems = append(problems, fmt.Errorf("update fence journal: %w", err))
			return false
		}
		return true
	}
	expired := lease.Record{WriterNode: e.Self, Epoch: e.Cluster.Epoch, LeaseExpiresAt: e.now()}
	if saved, err := lease.ReadFile(e.Layout(e.Self).WriterFile()); err == nil && saved.Epoch >= expired.Epoch && saved.WriterNode != "" {
		// Preserve conflict evidence and monotonicity even when revoking this
		// node's API lease from a stale registry.
		expired.WriterNode, expired.Epoch = saved.WriterNode, saved.Epoch
	}
	if err := e.WriteLeaseFile(ctx, e.Self, expired); err != nil {
		problems = append(problems, fmt.Errorf("expire API lease: %w", err))
	} else {
		journal.LeaseExpired = true
		record()
	}
	state, stateErr := postgresContainerState(ctx, x)
	if stateErr != nil {
		problems = append(problems, fmt.Errorf("inspect PostgreSQL container: %w", stateErr))
	}
	if journal.ReadOnlyPending && !journal.ReadOnlySet {
		problems = append(problems, fmt.Errorf("prior PostgreSQL fence mutation was interrupted; operator verification required"))
	}
	if state == "running" && journalErr == nil && journal.Writer == e.Self && journal.Epoch == e.Cluster.Epoch && journal.PreviousSetting == nil {
		rows, err := pgctl.Query(ctx, x, priorReadOnlySQL)
		switch {
		case err != nil:
			problems = append(problems, fmt.Errorf("read prior PostgreSQL read-only setting: %w", err))
		case len(rows) != 1 || len(rows[0]) != 6 || (rows[0][0] != "on" && rows[0][0] != "off") ||
			rows[0][4] == "" || rows[0][5] == "":
			problems = append(problems, fmt.Errorf("unexpected prior PostgreSQL read-only setting"))
		default:
			row := rows[0]
			journal.PreviousSetting = &readOnlySetting{
				Default: row[0], Source: row[1], SourceFile: row[2], AutoConfValue: row[3],
				SystemIdentifier: row[4], Timeline: row[5],
			}
			if journal.PreviousSetting.Default == "off" && journal.PreviousSetting.AutoConfValue != "on" {
				journal.ReadOnlyPending = true
				if record() {
					if err := pgctl.SetDefaultReadOnly(ctx, x, true); err != nil {
						problems = append(problems, fmt.Errorf("set PostgreSQL read-only: %w", err))
					} else {
						journal.ReadOnlySet = true
						record()
					}
				}
			} else {
				record()
			}
		}
	}
	// Expiring the API lease and changing the SQL default cannot end all
	// existing connections. Stop both services when PostgreSQL may be active.
	stop := "docker stop -t 2 qabas1-postgres qabas1-minio >/dev/null"
	if state == "exited" || state == "dead" {
		stop = "docker stop -t 2 qabas1-minio >/dev/null"
	}
	stopCtx, stopCancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer stopCancel()
	if _, err := nodeexec.Output(stopCtx, x, stop); err != nil {
		problems = append(problems, fmt.Errorf("stop writer data services: %w", err))
	} else {
		journal.ServicesStopped = true
		record()
	}
	res.Fenced = len(problems) == 0
	return errors.Join(problems...)
}

const priorReadOnlySQL = `SELECT setting, source, COALESCE(sourcefile, ''),
COALESCE((SELECT setting FROM pg_file_settings
WHERE name = 'default_transaction_read_only'
  AND sourcefile LIKE '%/postgresql.auto.conf'
ORDER BY seqno DESC LIMIT 1), ''),
(SELECT system_identifier FROM pg_control_system()),
(SELECT timeline_id FROM pg_control_checkpoint())
FROM pg_settings WHERE name = 'default_transaction_read_only';`

func postgresContainerState(ctx context.Context, x nodeexec.Executor) (string, error) {
	state, err := nodeexec.Output(ctx, x, "docker inspect -f '{{.State.Status}}' "+pgctl.Container)
	if err != nil {
		return "", err
	}
	state = strings.TrimSpace(state)
	if state == "" {
		return "", fmt.Errorf("Docker returned an empty container state")
	}
	return state, nil
}

func (e *Engine) pgImageRef() string {
	if v := e.Images["POSTGRES_IMAGE"]; v != "" {
		return v
	}
	return nodestack.DefaultPostgresImage
}

// probeTimeout bounds each peer probe; an unreachable or hung promotable peer
// has unknown writer state and causes renewal to self-fence.
var probeTimeout = 4 * time.Second

// otherWriter asks every provisioned peer's PostgreSQL (over WireGuard, as the
// replication role) whether it is out of recovery, in parallel. Only a peer of this
// cluster (same system identifier as the writer, when known) counts. Returns the
// first writable peer in registry order.
func (e *Engine) otherWriter(ctx context.Context, systemID string) (string, []string) {
	pw, err := cluster.ReadSecret(e.Paths, cluster.SharedScope, cluster.SecretReplicationPassword)
	if err != nil || pw == "" {
		return "", []string{"peer writer probes unavailable: replication password missing"}
	}
	x, err := e.Exec(ctx, e.Self)
	if err != nil {
		return "", []string{"peer writer probes unavailable: writer executor failed"}
	}
	writable := make([]bool, len(e.Cluster.Nodes))
	unknown := make([]bool, len(e.Cluster.Nodes))
	var wg sync.WaitGroup
	for i, n := range e.Cluster.Nodes {
		if n.Name == e.Self || n.WGIP == "" || !e.provisioned(n.Name) {
			continue
		}
		wg.Add(1)
		go func(i int, ip string) {
			defer wg.Done()
			writable[i], unknown[i] = probeWritableResult(ctx, x, ip, pw, systemID)
		}(i, n.WGIP)
	}
	wg.Wait()
	for i, w := range writable {
		if w {
			return e.Cluster.Nodes[i].Name, nil
		}
	}
	var warnings []string
	unknownCount := 0
	for i, bad := range unknown {
		if bad && e.Cluster.Nodes[i].Promotable {
			unknownCount++
			if len(warnings) < 3 {
				warnings = append(warnings, fmt.Sprintf("promotable peer %s PostgreSQL probe unknown; check container-to-WireGuard path with qabas dr check", e.Cluster.Nodes[i].Name))
			}
		}
	}
	if unknownCount > len(warnings) {
		warnings = append(warnings, fmt.Sprintf("%d additional promotable peer probes unknown", unknownCount-len(warnings)))
	}
	return "", warnings
}

// provisioned is false for nodes still being added or invited: whatever PostgreSQL
// answers at their address is not (yet) a member of this cluster.
func (e *Engine) provisioned(node string) bool {
	st, err := replica.LoadState(e.Paths, node)
	return err != nil || st == nil || st.Phase == replica.PhaseReady
}

func probeWritable(ctx context.Context, x nodeexec.Executor, ip, pw, systemID string) bool {
	writable, _ := probeWritableResult(ctx, x, ip, pw, systemID)
	return writable
}

func probeWritableResult(ctx context.Context, x nodeexec.Executor, ip, pw, systemID string) (bool, bool) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	conn := fmt.Sprintf("host=%s port=5432 dbname=postgres user=%s sslmode=require gssencmode=disable connect_timeout=2", ip, pgctl.ReplicationRole)
	inner := `read -r PGPASSWORD; export PGPASSWORD; exec psql -X -At ` + nodeexec.Quote(conn) +
		` -c ` + nodeexec.Quote(`SELECT pg_is_in_recovery(), (SELECT system_identifier FROM pg_control_system())`)
	script := `docker exec -i ` + pgctl.Container + ` sh -c ` + nodeexec.Quote(inner)
	res, err := x.Run(ctx, script, strings.NewReader(pw+"\n"))
	if err != nil || res.ExitCode != 0 {
		return false, true
	}
	inRecovery, sysID, _ := strings.Cut(strings.TrimSpace(res.Stdout), "|")
	if (inRecovery != "t" && inRecovery != "f") || sysID == "" {
		return false, true
	}
	return inRecovery == "f" && (systemID == "" || sysID == systemID), false
}

// Release expires the writer's lease immediately (planned switchover).
func (e *Engine) Release(ctx context.Context, node string, epoch int64) lease.Outcome {
	if e.Cluster.RefuseWriterTransition() != nil {
		return lease.Outcome{}
	}
	now := e.now()
	r := lease.Record{WriterNode: node, Epoch: epoch, LeaseExpiresAt: now, RenewedAt: now}
	_ = e.WriteLeaseFile(ctx, node, r)
	return lease.Acquire(ctx, e.Witnesses, r)
}

// Grant acquires a new epoch for node at the witnesses and writes its writer.json.
func (e *Engine) Grant(ctx context.Context, node string, epoch int64) (lease.Outcome, error) {
	if err := e.Cluster.RefuseWriterTransition(); err != nil {
		return lease.Outcome{}, err
	}
	if err := e.Cluster.ValidateLeaseMode(e.Cluster.LeaseMode); err != nil {
		return lease.Outcome{}, fmt.Errorf("refuse lease grant: %w", err)
	}
	if e.Cluster.LeaseMode == cluster.LeaseModeStrict {
		if err := e.requireDurabilityProof(ctx, node); err != nil {
			return lease.Outcome{}, fmt.Errorf("refuse writer lease grant without durability proof: %w", err)
		}
	}
	now := e.now()
	r := lease.Record{WriterNode: node, Epoch: epoch, LeaseExpiresAt: now.Add(e.ttl()), RenewedAt: now}
	if e.Cluster.LeaseMode == cluster.LeaseModeLocalOnly {
		return lease.Outcome{Granted: true, LocalOnly: true}, e.WriteLeaseFile(ctx, node, r)
	}
	out := lease.Acquire(ctx, e.Witnesses, r)
	if !out.Granted {
		return out, fmt.Errorf("witness quorum refused epoch %d for %s (%d/%d accepted)", epoch, node, out.Accepted, out.Needed)
	}
	return out, e.WriteLeaseFile(ctx, node, r)
}

// Timer units.
const (
	LeaseService = "qabas-dr-lease.service"
	LeaseTimer   = "qabas-dr-lease.timer"
	CheckService = "qabas-dr-check.service"
	CheckTimer   = "qabas-dr-check.timer"
)

func leaseUnits(binary string) (service, timer string) {
	service = `[Unit]
Description=QabasOne writer lease renewal
After=docker.service network-online.target

[Service]
Type=oneshot
ExecStart=` + binary + ` dr lease renew --quiet
TimeoutStartSec=25s
`
	timer = `[Unit]
Description=QabasOne writer lease renewal timer

[Timer]
OnBootSec=10s
OnUnitActiveSec=20s
AccuracySec=1s

[Install]
WantedBy=timers.target
`
	return service, timer
}

func checkUnits(binary string) (service, timer string) {
	service = `[Unit]
Description=QabasOne DR container path check
After=docker.service network-online.target

[Service]
Type=oneshot
ExecStart=` + binary + ` dr check
TimeoutStartSec=30s
`
	timer = `[Unit]
Description=QabasOne DR container path check timer

[Timer]
OnBootSec=30s
OnCalendar=*:0/5
AccuracySec=10s

[Install]
WantedBy=timers.target
`
	return service, timer
}

// InstallTimer installs and starts the lease timer on a node.
func (e *Engine) InstallTimer(ctx context.Context, node, binary string) error {
	if err := e.Cluster.ValidateLeaseMode(e.Cluster.LeaseMode); err != nil {
		return fmt.Errorf("refuse lease timer installation: %w", err)
	}
	if e.Cluster.LeaseMode == cluster.LeaseModeFixedWriter {
		if node != e.Self {
			return fmt.Errorf("fixed-writer observation timer must be installed on the local enrolled writer")
		}
		if err := e.fixedWriterIdentity(); err != nil {
			return err
		}
	}
	x, err := e.Exec(ctx, node)
	if err != nil {
		return err
	}
	svc, tmr := leaseUnits(binary)
	if e.Cluster.LeaseMode == cluster.LeaseModeFixedWriter {
		svc = strings.Replace(svc, "QabasOne writer lease renewal", "QabasOne fixed-writer API readiness observation", 1)
		tmr = strings.Replace(tmr, "QabasOne writer lease renewal timer", "QabasOne fixed-writer observation timer", 1)
	}
	if err := nodeexec.WriteFile(ctx, x, "/etc/systemd/system/"+LeaseService, []byte(svc), 0o644); err != nil {
		return err
	}
	if err := nodeexec.WriteFile(ctx, x, "/etc/systemd/system/"+LeaseTimer, []byte(tmr), 0o644); err != nil {
		return err
	}
	csvc, ctmr := checkUnits(binary)
	if err := nodeexec.WriteFile(ctx, x, "/etc/systemd/system/"+CheckService, []byte(csvc), 0o644); err != nil {
		return err
	}
	if err := nodeexec.WriteFile(ctx, x, "/etc/systemd/system/"+CheckTimer, []byte(ctmr), 0o644); err != nil {
		return err
	}
	_, err = nodeexec.Output(ctx, x, "systemctl daemon-reload && systemctl enable --now "+LeaseTimer+" "+CheckTimer+" >/dev/null")
	return err
}

// StopTimer disables the lease timer (the node stops renewing).
func (e *Engine) StopTimer(ctx context.Context, node string) error {
	x, err := e.Exec(ctx, node)
	if err != nil {
		return err
	}
	_, err = nodeexec.Output(ctx, x, "systemctl disable --now "+LeaseTimer+" >/dev/null 2>&1 || true; systemctl disable --now "+CheckTimer+" >/dev/null 2>&1 || true")
	return err
}

// InitWriterLease is the replica.AddOptions.Lease hook: first epoch, first lease,
// timer on the writer.
func (e *Engine) InitWriterLease(binary string) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if err := e.Cluster.RefuseWriterTransition(); err != nil {
			return err
		}
		w := e.Cluster.Primary()
		if w == nil {
			return fmt.Errorf("no primary in registry")
		}
		if e.Cluster.Writer == "" {
			e.Cluster.Writer = w.Name
		}
		if e.Cluster.Epoch == 0 {
			e.Cluster.Epoch = 1
		}
		if err := cluster.Save(e.Paths, e.Cluster); err != nil {
			return err
		}
		if _, err := e.Grant(ctx, w.Name, e.Cluster.Epoch); err != nil {
			return err
		}
		return e.InstallTimer(ctx, w.Name, binary)
	}
}
