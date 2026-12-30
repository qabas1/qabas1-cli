package dr

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/qabas1/qabas1-cli/internal/nodestack"
)

type fenceJournal struct {
	Writer               string            `json:"writer"`
	Epoch                int64             `json:"epoch"`
	At                   time.Time         `json:"at"`
	Reason               string            `json:"reason"`
	Initiator            string            `json:"initiator"`
	PreviousSetting      *readOnlySetting  `json:"previousSetting,omitempty"`
	ReadOnlyPending      bool              `json:"readOnlyPending"`
	ReadOnlySet          bool              `json:"readOnlySet"`
	LeaseExpired         bool              `json:"leaseExpired"`
	ServicesStopped      bool              `json:"servicesStopped"`
	RecoveryStarted      bool              `json:"recoveryStarted,omitempty"`
	ReplayBeforeRecovery map[string]string `json:"replayBeforeRecovery,omitempty"`
}

type readOnlySetting struct {
	Default          string `json:"default"`
	Source           string `json:"source"`
	SourceFile       string `json:"sourceFile,omitempty"`
	AutoConfValue    string `json:"autoConfValue,omitempty"`
	SystemIdentifier string `json:"systemIdentifier"`
	Timeline         string `json:"timeline"`
}

func (e *Engine) fenceJournalPath() string {
	l := nodestack.LocalLayout(e.Paths.ConfigDir, e.Paths.StateDir)
	return filepath.Join(l.AuditDir, "lease-fence.json")
}

func (e *Engine) loadFenceJournal(reason string) (fenceJournal, error) {
	j, err := e.readFenceJournal()
	if errors.Is(err, os.ErrNotExist) {
		j = fenceJournal{Writer: e.Self, Epoch: e.Cluster.Epoch, At: e.now(), Reason: reason, Initiator: "dr lease renew"}
		return j, e.saveFenceJournal(j)
	}
	return j, err
}

func (e *Engine) readFenceJournal() (fenceJournal, error) {
	return readFenceJournalAt(e.fenceJournalPath())
}

func readFenceJournalAt(path string) (fenceJournal, error) {
	var j fenceJournal
	b, err := os.ReadFile(path)
	if err != nil {
		return j, err
	}
	if err := json.Unmarshal(b, &j); err != nil {
		return j, err
	}
	if j.Writer == "" || j.At.IsZero() || j.Initiator != "dr lease renew" ||
		(j.ReadOnlyPending && j.PreviousSetting == nil) {
		return j, fmt.Errorf("invalid lease fence journal")
	}
	return j, nil
}

func (e *Engine) saveFenceJournal(j fenceJournal) error {
	path := e.fenceJournalPath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".lease-fence-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	writeErr := json.NewEncoder(f).Encode(j)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
