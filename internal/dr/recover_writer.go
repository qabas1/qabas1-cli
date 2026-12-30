package dr

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/qabas1/qabas1-cli/internal/cluster"
	"github.com/qabas1/qabas1-cli/internal/lease"
	"github.com/qabas1/qabas1-cli/internal/lock"
	"github.com/qabas1/qabas1-cli/internal/nodeexec"
	"github.com/qabas1/qabas1-cli/internal/nodestack"
	"github.com/qabas1/qabas1-cli/internal/pgctl"
	"gopkg.in/yaml.v3"
)

type RecoveryReport struct {
	Writer            string         `json:"writer"`
	Epoch             int64          `json:"epoch"`
	State             string         `json:"state"`
	Fence             *fenceJournal  `json:"fence,omitempty"`
	Peers             []recoveryPeer `json:"peers,omitempty"`
	Services          []string       `json:"services"`
	Refusal           string         `json:"refusal,omitempty"`
	Archive           string         `json:"archive,omitempty"`
	AutomaticRenewals int            `json:"automaticRenewals,omitempty"`
}

// VerifyWriterRecovery observes the running timer without holding the operations
// lock, so normal renewal can run during all three observations.
func (e *Engine) VerifyWriterRecovery(ctx context.Context) (r RecoveryReport, retErr error) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	return e.verifyWriterRecovery(ctx, func() error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			return nil
		}
	})
}

func (e *Engine) verifyWriterRecovery(ctx context.Context, wait func() error) (r RecoveryReport, retErr error) {
	r = RecoveryReport{Writer: e.Self, Epoch: e.Cluster.Epoch, State: "awaiting-automatic-renewals"}
	defer func() {
		if retErr != nil {
			r.Refusal = retErr.Error()
		}
	}()
	x, err := e.Exec(ctx, e.Self)
	if err != nil {
		return r, err
	}
	archives, err := filepath.Glob(e.fenceJournalPath() + ".*.recovered")
	if err != nil || len(archives) == 0 {
		return r, fmt.Errorf("no completed writer recovery journal to verify")
	}
	r.Archive = archives[len(archives)-1]
	j, err := readFenceJournalAt(r.Archive)
	if err != nil {
		return r, err
	}
	if err := validateRecoveryJournal(j, e.Self, e.Cluster.Epoch); err != nil {
		return r, err
	}
	r.Fence = &j
	baseline, err := e.localWriterRecord()
	if err != nil {
		return r, err
	}
	trigger, err := nodeexec.Output(ctx, x, "systemctl show --property=LastTriggerUSecMonotonic --value "+LeaseTimer)
	if err != nil {
		return r, err
	}
	for r.AutomaticRenewals < 3 {
		if err := wait(); err != nil {
			return r, fmt.Errorf("observed %d of 3 automatic renewals: %w", r.AutomaticRenewals, err)
		}
		if err := e.checkLocalWriter(); err != nil {
			return r, err
		}
		current, err := e.localWriterRecord()
		if err != nil || !current.Valid(e.now()) {
			return r, fmt.Errorf("writer lease is no longer valid during verification")
		}
		if !current.RenewedAt.After(baseline.RenewedAt) {
			continue
		}
		next, err := nodeexec.Output(ctx, x, "systemctl show --property=LastTriggerUSecMonotonic --value "+LeaseTimer)
		if err != nil {
			return r, err
		}
		if next == "" || next == trigger {
			continue
		}
		service, err := nodeexec.Output(ctx, x, "systemctl show --property=ActiveState,Result "+LeaseService)
		if err != nil {
			return r, err
		}
		if !strings.Contains(service, "ActiveState=inactive") || !strings.Contains(service, "Result=success") {
			continue
		}
		if err := e.verifyRecoveredServices(ctx, x, current, j, &r); err != nil {
			return r, err
		}
		baseline, trigger = current, next
		r.AutomaticRenewals++
	}
	for _, peer := range r.Peers {
		before, firstErr := pgctl.ParseLSN(j.ReplayBeforeRecovery[peer.Node])
		after, lastErr := pgctl.ParseLSN(peer.ReplayLSN)
		if firstErr != nil || lastErr != nil || after <= before {
			return r, fmt.Errorf("%s: replay has not advanced from the recorded pre-recovery position", peer.Node)
		}
	}
	r.State = "verified"
	return r, nil
}

func (e *Engine) verifyRecoveredServices(ctx context.Context, x nodeexec.Executor, current lease.Record, j fenceJournal, r *RecoveryReport) error {
	st, err := pgctl.GetStatus(ctx, x)
	if err != nil || st.InRecovery || st.TxReadOnly || st.EffectiveReadOnly ||
		j.PreviousSetting.SystemIdentifier != st.SystemID || j.PreviousSetting.Timeline != strconv.Itoa(st.Timeline) {
		return fmt.Errorf("writer PostgreSQL is not writable")
	}
	if err := e.VerifyAPIWriterLease(ctx, e.Self, current); err != nil {
		return err
	}
	h, err := e.APIHealth(ctx, e.Self)
	if err != nil || h.ReadOnly || h.Node != e.Self {
		return fmt.Errorf("writer API is not ready for writes")
	}
	if err := e.VerifyAPIRoutesReady(ctx, e.Self); err != nil {
		return err
	}
	if _, err := nodeexec.Output(ctx, x, "docker exec qabas1-minio curl -fsS --max-time 3 http://127.0.0.1:9000/minio/health/live >/dev/null"); err != nil {
		return err
	}
	r.Peers, err = e.recoveryPeers(ctx, x, st)
	return err
}

type recoveryPeer struct {
	Node      string `json:"node"`
	Slot      string `json:"slot"`
	Timeline  int    `json:"timeline"`
	ReplayLSN string `json:"replayLSN"`
}

// RecoverWriter is deliberately limited to local-only, direct physical standbys
// and a completed, attributable CLI fence. Apply requires the operations lock.
func (e *Engine) RecoverWriter(ctx context.Context, apply bool, confirm string) (report RecoveryReport, retErr error) {
	report = RecoveryReport{
		Writer: e.Self, Epoch: e.Cluster.Epoch, State: "refused",
		Services: []string{"PostgreSQL", "API writer lease", "MinIO health", LeaseTimer},
	}
	defer func() {
		if retErr != nil {
			report.Refusal = retErr.Error()
		}
	}()
	if e.Cluster.LeaseMode != cluster.LeaseModeLocalOnly {
		return report, fmt.Errorf("writer recovery requires local-only mode; strict recovery needs independent durability and fencing proof")
	}
	if apply && confirm != e.Self {
		return report, fmt.Errorf("confirm the enrolled writer name %q to apply", e.Self)
	}
	if apply {
		l, err := lock.Acquire(e.Paths.LockPath, lock.Info{Limit: 3 * time.Minute})
		if err != nil {
			return report, fmt.Errorf("acquire writer recovery lock: %w", err)
		}
		defer l.Release()
	}
	j, err := e.readFenceJournal()
	if errors.Is(err, os.ErrNotExist) {
		return report, fmt.Errorf("no fence journal: preserve administrator settings and escalate legacy fences for operator recovery")
	}
	if err != nil {
		return report, fmt.Errorf("read fence journal: %w", err)
	}
	report.Fence = &j
	if err := validateRecoveryJournal(j, e.Self, e.Cluster.Epoch); err != nil {
		return report, err
	}
	x, err := e.Exec(ctx, e.Self)
	if err != nil {
		return report, err
	}
	if _, err := nodeexec.Output(ctx, x, "systemctl is-enabled --quiet "+LeaseTimer); err != nil {
		return report, fmt.Errorf("verify the renewal timer is enabled: %w", err)
	}
	restored, err := e.recoveryEvidence(ctx, x, j, &report)
	if err != nil {
		return report, err
	}
	report.State = "ready"
	if !apply {
		return report, nil
	}
	report.State = "partial"
	if !restored {
		j.RecoveryStarted = true
		if len(j.ReplayBeforeRecovery) == 0 {
			j.ReplayBeforeRecovery = make(map[string]string, len(report.Peers))
			for _, peer := range report.Peers {
				j.ReplayBeforeRecovery[peer.Node] = peer.ReplayLSN
			}
		}
		if err := e.saveFenceJournal(j); err != nil {
			return report, fmt.Errorf("record recovery intent: %w", err)
		}
		if err := e.checkRecoveryAuthority(j); err != nil {
			return report, err
		}
		if err := restoreWriterReadOnly(ctx, x, *j.PreviousSetting); err != nil {
			return report, fmt.Errorf("restore PostgreSQL setting with expired API lease: %w", err)
		}
	}
	if err := waitForWriterSetting(ctx, x, *j.PreviousSetting); err != nil {
		return report, err
	}
	restored, err = e.recoveryEvidence(ctx, x, j, &report)
	if err != nil {
		return report, err
	}
	if !restored {
		return report, fmt.Errorf("PostgreSQL setting was not restored")
	}
	if _, err := pgctl.Query(ctx, x, "BEGIN; CREATE TEMP TABLE qabas_recovery_probe (ok boolean); INSERT INTO qabas_recovery_probe VALUES (true); ROLLBACK;"); err != nil {
		return report, fmt.Errorf("fresh PostgreSQL write and rollback failed: %w", err)
	}
	if _, err := e.recoveryEvidence(ctx, x, j, &report); err != nil {
		return report, err
	}
	if _, err := nodeexec.Output(ctx, x, "systemctl start "+LeaseTimer); err != nil {
		return report, fmt.Errorf("start the renewal timer: %w", err)
	}
	archive := e.fenceJournalPath() + "." + j.At.UTC().Format("20060102T150405.000000000Z") + ".recovered"
	if _, err := os.Lstat(archive); !errors.Is(err, os.ErrNotExist) {
		return report, fmt.Errorf("cannot safely archive the fence journal at %s", archive)
	}
	if err := os.Rename(e.fenceJournalPath(), archive); err != nil {
		return report, fmt.Errorf("archive the verified fence journal: %w", err)
	}
	report.Archive = archive
	renewal, err := e.Renew(ctx)
	if err != nil || !renewal.Renewed {
		// Leave a newly recorded fence in place if Renew encountered a
		// conflicting epoch or identity. Otherwise restore the existing fence.
		if _, statErr := os.Lstat(e.fenceJournalPath()); errors.Is(statErr, os.ErrNotExist) {
			restoreErr := os.Rename(archive, e.fenceJournalPath())
			err = errors.Join(err, restoreErr)
			if restoreErr == nil {
				report.Archive = ""
			}
		}
		if !renewal.Fenced {
			failed := RenewResult{Reason: "writer recovery could not establish renewal"}
			err = errors.Join(err, e.selfFence(ctx, &failed))
		}
		return report, errors.Join(fmt.Errorf("writer lease was not renewed: %s", renewal.Reason), err)
	}
	report.State = "awaiting-automatic-renewals"
	return report, nil
}

func validateRecoveryJournal(j fenceJournal, writer string, epoch int64) error {
	p := j.PreviousSetting
	if j.Writer != writer || j.Epoch != epoch || !j.LeaseExpired || !j.ReadOnlySet || p == nil {
		return fmt.Errorf("fence predates current authority or lacks a confirmed CLI mutation")
	}
	if p.Default != "off" || (p.AutoConfValue != "" && p.AutoConfValue != "off") ||
		p.SystemIdentifier == "" || p.Timeline == "" {
		return fmt.Errorf("prior PostgreSQL settings do not establish an attributable, writable primary")
	}
	return nil
}

func (e *Engine) checkRecoveryAuthority(j fenceJournal) error {
	record, err := e.localWriterRecord()
	if err != nil {
		return err
	}
	if record.Valid(e.now()) {
		return fmt.Errorf("the API writer lease is active; recovery requires a gated writer")
	}
	current, err := e.readFenceJournal()
	if err != nil {
		return err
	}
	if current.Writer != j.Writer || current.Epoch != j.Epoch || !current.At.Equal(j.At) ||
		current.RecoveryStarted != j.RecoveryStarted || current.PreviousSetting == nil ||
		*current.PreviousSetting != *j.PreviousSetting {
		return fmt.Errorf("fence journal changed during recovery")
	}
	return validateRecoveryJournal(current, e.Self, e.Cluster.Epoch)
}

func (e *Engine) recoveryEvidence(ctx context.Context, x nodeexec.Executor, j fenceJournal, report *RecoveryReport) (bool, error) {
	if err := e.checkRecoveryAuthority(j); err != nil {
		return false, err
	}
	marker, err := nodeexec.Output(ctx, x, demotionStateScript)
	if err != nil || marker != "clear" {
		return false, fmt.Errorf("cannot prove PostgreSQL is running without an explicit demotion marker")
	}
	p := *j.PreviousSetting
	current, err := readWriterSetting(ctx, x)
	if err != nil {
		return false, err
	}
	st, err := pgctl.GetStatus(ctx, x)
	if err != nil || st.InRecovery || st.SystemID != p.SystemIdentifier || strconv.Itoa(st.Timeline) != p.Timeline ||
		current.SystemIdentifier != p.SystemIdentifier || current.Timeline != p.Timeline {
		return false, fmt.Errorf("writer PostgreSQL identity, primary role or timeline cannot be verified")
	}
	restored := j.RecoveryStarted && current == p && !st.TxReadOnly && !st.EffectiveReadOnly
	if !restored && !(st.TxReadOnly && st.EffectiveReadOnly && current.Default == "on" &&
		current.AutoConfValue == "on" && strings.HasSuffix(current.SourceFile, "/postgresql.auto.conf")) {
		return false, fmt.Errorf("current PostgreSQL policy differs from the journaled CLI fence")
	}
	h, err := e.APIHealth(ctx, e.Self)
	if err != nil || !h.ReadOnly || h.Node != e.Self {
		return false, fmt.Errorf("cannot verify that the enrolled writer API is read-only")
	}
	record, err := lease.ReadFile(e.Layout(e.Self).WriterFile())
	if err != nil || record.Valid(e.now()) {
		return false, fmt.Errorf("cannot verify an expired local API lease")
	}
	if err := e.VerifyAPIWriterLease(ctx, e.Self, record); err != nil {
		return false, err
	}
	if _, err := nodeexec.Output(ctx, x, "docker exec qabas1-minio curl -fsS --max-time 3 http://127.0.0.1:9000/minio/health/live >/dev/null"); err != nil {
		return false, fmt.Errorf("cannot verify local MinIO health: %w", err)
	}
	peers, err := e.recoveryPeers(ctx, x, st)
	report.Peers = peers
	return restored, err
}

func readWriterSetting(ctx context.Context, x nodeexec.Executor) (readOnlySetting, error) {
	rows, err := pgctl.Query(ctx, x, priorReadOnlySQL)
	if err != nil {
		return readOnlySetting{}, err
	}
	if len(rows) != 1 || len(rows[0]) != 6 {
		return readOnlySetting{}, fmt.Errorf("unexpected PostgreSQL setting evidence")
	}
	r := rows[0]
	return readOnlySetting{
		Default: r[0], Source: r[1], SourceFile: r[2], AutoConfValue: r[3],
		SystemIdentifier: r[4], Timeline: r[5],
	}, nil
}

func restoreWriterReadOnly(ctx context.Context, x nodeexec.Executor, previous readOnlySetting) error {
	stmt := "ALTER SYSTEM RESET default_transaction_read_only;"
	if previous.AutoConfValue == "off" {
		stmt = "ALTER SYSTEM SET default_transaction_read_only = off;"
	}
	rows, err := pgctl.Query(ctx, x, "SET default_transaction_read_only = off;\n"+stmt+"\nSELECT pg_reload_conf();")
	if err != nil {
		return err
	}
	if len(rows) != 1 || len(rows[0]) != 1 || rows[0][0] != "t" {
		return fmt.Errorf("PostgreSQL did not confirm reload")
	}
	return nil
}

func waitForWriterSetting(ctx context.Context, x nodeexec.Executor, previous readOnlySetting) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		setting, err := readWriterSetting(ctx, x)
		if err == nil && setting == previous {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("PostgreSQL did not confirm the prior policy in a fresh session: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func (e *Engine) recoveryPeers(ctx context.Context, x nodeexec.Executor, writer pgctl.Status) ([]recoveryPeer, error) {
	standbys := e.Cluster.Standbys()
	if len(standbys) == 0 {
		return nil, fmt.Errorf("at least one enrolled physical standby is required")
	}
	migrations, err := migrationState(ctx, x)
	if err != nil {
		return nil, err
	}
	replication, err := pgctl.Replication(ctx, x)
	if err != nil {
		return nil, err
	}
	slots, err := pgctl.Slots(ctx, x)
	if err != nil {
		return nil, err
	}
	var peers []recoveryPeer
	keys := map[string]bool{}
	for _, n := range standbys {
		if n.SSHHostKey == "" || keys[n.SSHHostKey] || n.WGIP == "" || n.Relay || (n.Upstream != "" && n.Upstream != e.Self) {
			return peers, fmt.Errorf("%s lacks a distinct pinned SSH identity or uses an unsupported recovery path", n.Name)
		}
		keys[n.SSHHostKey] = true
		peer, err := e.recoveryStandby(ctx, n, writer, migrations, slots, replication)
		if err != nil {
			return peers, fmt.Errorf("%s: %w", n.Name, err)
		}
		peers = append(peers, peer)
	}
	return peers, nil
}

func (e *Engine) recoveryStandby(ctx context.Context, n cluster.Node, writer pgctl.Status, migrations string, slots []pgctl.SlotRow, replication []pgctl.ReplicationRow) (recoveryPeer, error) {
	peer := recoveryPeer{Node: n.Name, Slot: cluster.SlotName(n.Name)}
	rx, err := e.Exec(ctx, n.Name)
	if err != nil {
		return peer, err
	}
	layout := e.Layout(n.Name)
	env, err := nodeexec.Output(ctx, rx, "cat -- "+nodeexec.Quote(layout.NodeEnvFile()))
	nodeEnv := nodestack.ParseEnv([]byte(env))
	if err != nil || nodeEnv["QABAS_NODE"] != n.Name || nodeEnv["QABAS_SITE_ROLE"] != cluster.RoleStandby {
		return peer, fmt.Errorf("enrolled standby identity mismatch")
	}
	config, err := nodeexec.Output(ctx, rx, "cat -- "+nodeexec.Quote(path.Join(layout.ConfigDir, "cluster.yaml")))
	var observed cluster.Cluster
	if err != nil || yaml.Unmarshal([]byte(config), &observed) != nil || observed.Name != e.Cluster.Name ||
		observed.Writer != e.Self || observed.Epoch != e.Cluster.Epoch ||
		observed.LeaseMode != cluster.LeaseModeLocalOnly || observed.ValidateLeaseMode(observed.LeaseMode) != nil {
		return peer, fmt.Errorf("standby registry disagrees with current local-only authority")
	}
	st, err := pgctl.GetStatus(ctx, rx)
	replayed, replayErr := pgctl.ParseLSN(st.ReplayLSN)
	if err != nil || replayErr != nil || replayed == 0 || !st.InRecovery || !st.EffectiveReadOnly ||
		st.WalReceiver != "streaming" || st.SystemID != writer.SystemID || st.Timeline != writer.Timeline {
		return peer, fmt.Errorf("fresh streaming recovery role, timeline or replay evidence is missing")
	}
	recv, err := pgctl.Query(ctx, rx, `SELECT slot_name, sender_host, received_tli FROM pg_stat_wal_receiver
WHERE status = 'streaming' AND last_msg_receipt_time > clock_timestamp() - interval '15 seconds';`)
	if err != nil || len(recv) != 1 || len(recv[0]) != 3 || recv[0][0] != peer.Slot ||
		recv[0][1] != e.Cluster.Primary().WGIP || recv[0][2] != strconv.Itoa(st.Timeline) ||
		!matchingPhysicalSender(n, peer.Slot, slots, replication) {
		return peer, fmt.Errorf("streaming receiver and writer's physical slot do not match the enrolled standby")
	}
	peerMigrations, err := migrationState(ctx, rx)
	if err != nil || peerMigrations != migrations {
		return peer, fmt.Errorf("standby migration history does not match the writer")
	}
	peer.Timeline, peer.ReplayLSN = st.Timeline, st.ReplayLSN
	return peer, nil
}

func matchingPhysicalSender(n cluster.Node, name string, slots []pgctl.SlotRow, replication []pgctl.ReplicationRow) bool {
	for _, slot := range slots {
		if slot.Name != name || !slot.Active || slot.ActivePID == 0 {
			continue
		}
		for _, sender := range replication {
			lsn, err := pgctl.ParseLSN(sender.ReplayLSN)
			if sender.PID == slot.ActivePID && sender.ClientAddr == n.WGIP &&
				sender.Application == cluster.ApplicationName(n.Name) && sender.State == "streaming" && err == nil && lsn > 0 {
				return true
			}
		}
	}
	return false
}

func migrationState(ctx context.Context, x nodeexec.Executor) (string, error) {
	rows, err := pgctl.Query(ctx, x, `SELECT count(*) FILTER (WHERE finished_at IS NULL AND rolled_back_at IS NULL),
COALESCE(md5(string_agg(migration_name || ':' || checksum, ',' ORDER BY migration_name)
  FILTER (WHERE finished_at IS NOT NULL AND rolled_back_at IS NULL)), '')
FROM "_prisma_migrations";`)
	if err != nil || len(rows) != 1 || len(rows[0]) != 2 || rows[0][0] != "0" || rows[0][1] == "" {
		return "", fmt.Errorf("%s: migration history unavailable or migrations unfinished", x.Node())
	}
	return rows[0][1], nil
}
