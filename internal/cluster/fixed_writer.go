package cluster

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"

	"github.com/qabas1/qabas1-cli/internal/paths"
	"gopkg.in/yaml.v3"
)

const (
	LeaseModeFixedWriter = "fixed-writer"
	// Old CLIs refuse to load this schema before attempting a lease operation.
	FixedWriterSchema = 2
)

type FixedWriterPolicy struct {
	Node             string `yaml:"node" json:"node"`
	Epoch            int64  `yaml:"epoch" json:"epoch"`
	CredentialSHA256 string `yaml:"credentialSHA256" json:"credentialSHA256"`
	SystemIdentifier string `yaml:"systemIdentifier" json:"systemIdentifier"`
}

func (c *Cluster) validateFixedWriter() error {
	p := c.FixedWriter
	if c.SchemaVersion != FixedWriterSchema && c.LeaseMode != LeaseModeFixedWriter && p == nil {
		return nil
	}
	if c.SchemaVersion != FixedWriterSchema || c.LeaseMode != LeaseModeFixedWriter || p == nil {
		return fmt.Errorf("fixed-writer mode requires a schema 2 enrolled writer policy")
	}
	w := c.Node(p.Node)
	id, idErr := strconv.ParseUint(p.SystemIdentifier, 10, 64)
	digest, digestErr := hex.DecodeString(p.CredentialSHA256)
	if c.Name == "" || w == nil || w.Role != RolePrimary || p.Node != c.Writer || p.Epoch <= 0 || p.Epoch != c.Epoch ||
		idErr != nil || id == 0 || digestErr != nil || len(digest) != sha256.Size || len(c.Witnesses) != 0 {
		return fmt.Errorf("invalid fixed-writer enrollment, writer epoch, or witness configuration")
	}
	for _, n := range c.Nodes {
		if n.Name != w.Name && (n.Role != RoleStandby || n.Promotable) {
			return fmt.Errorf("fixed-writer replica %s must be a non-promotable standby", n.Name)
		}
	}
	return nil
}

func (c *Cluster) RefuseWriterTransition() error {
	if c.SchemaVersion == FixedWriterSchema || c.FixedWriter != nil || c.LeaseMode == LeaseModeFixedWriter {
		return fmt.Errorf("writer transitions are disabled for fixed-writer clusters")
	}
	return nil
}

func preserveFixedWriter(p paths.Paths, next *Cluster) error {
	b, err := os.ReadFile(File(p))
	if errors.Is(err, os.ErrNotExist) {
		if next.FixedWriter != nil {
			return fmt.Errorf("fixed-writer enrollment requires out-of-band provisioning")
		}
		return nil
	}
	if err != nil {
		return err
	}
	var current Cluster
	if err := yaml.Unmarshal(b, &current); err != nil {
		return fmt.Errorf("check existing writer policy: %w", err)
	}
	if current.FixedWriter == nil && next.FixedWriter == nil && current.SchemaVersion != FixedWriterSchema {
		return nil
	}
	if current.FixedWriter == nil || next.FixedWriter == nil || *current.FixedWriter != *next.FixedWriter ||
		current.Name != next.Name || current.SchemaVersion != next.SchemaVersion || current.LeaseMode != next.LeaseMode {
		return fmt.Errorf("fixed-writer enrollment can only be changed by reprovisioning")
	}
	return nil
}

// FixedWriterCredentialPath is outside the config tree copied to replicas.
func FixedWriterCredentialPath(p paths.Paths) string {
	return filepath.Join(filepath.Dir(filepath.Clean(p.ConfigDir)), "qabas-writer-identity", "credential")
}

func (c *Cluster) VerifyFixedWriterCredential(p paths.Paths, node string) error {
	if err := c.validateFixedWriter(); err != nil {
		return err
	}
	if c.FixedWriter == nil || node != c.FixedWriter.Node {
		return fmt.Errorf("%s is not the enrolled fixed writer", node)
	}
	path := FixedWriterCredentialPath(p)
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("read independently provisioned writer credential: %w", err)
	}
	// Windows FileMode does not expose ACLs. Enrollment on that platform
	// requires the provisioning account to restrict the credential directory.
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0) || info.Size() < 32 || info.Size() > 4096 {
		return fmt.Errorf("writer credential must be a private regular file containing 32 to 4096 bytes")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	digest, _ := hex.DecodeString(c.FixedWriter.CredentialSHA256)
	if string(sum[:]) != string(digest) {
		return fmt.Errorf("local credential does not match the enrolled fixed writer")
	}
	return nil
}
