package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/qabas1/qabas1-cli/internal/dr"
	"github.com/spf13/cobra"
)

func newDRRecoverWriterCmd(f *flags) *cobra.Command {
	var apply bool
	var verify bool
	var confirm string
	cmd := &cobra.Command{
		Use:   "recover",
		Short: "Check or recover a journaled local-only writer fence",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e := load(f)
			if apply && f.DryRun {
				return fmt.Errorf("choose either --apply or --dry-run")
			}
			if apply && verify {
				return fmt.Errorf("choose either --apply or --verify")
			}
			if apply {
				if err := requireRoot(); err != nil {
					return err
				}
			}
			de, _, err := drEngine(cmd, e, true)
			if err != nil {
				return err
			}
			defer de.Close()
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
			defer cancel()
			var report dr.RecoveryReport
			var recoveryErr error
			if verify {
				report, recoveryErr = de.VerifyWriterRecovery(ctx)
			} else {
				report, recoveryErr = de.RecoverWriter(ctx, apply, confirm)
			}
			if apply || verify {
				audit(e, "dr-lease-recover", report.Writer, "", recoveryErr, report.State)
			}
			if f.JSON {
				if err := e.Out.Encode(report); err != nil {
					return err
				}
			} else {
				e.Out.Printf("Writer %s epoch %d, recovery [%s]\n", report.Writer, report.Epoch, report.State)
				if j := report.Fence; j != nil {
					e.Out.Printf("Fence from %s at %s: %s\n", j.Initiator, j.At.Format(time.RFC3339), j.Reason)
					if p := j.PreviousSetting; p != nil {
						e.Out.Printf("Prior PostgreSQL setting: %s (source: %s; auto.conf: %q; timeline: %s)\n",
							p.Default, p.Source, p.AutoConfValue, p.Timeline)
					}
				}
				for _, p := range report.Peers {
					e.Out.Printf("Standby %s: slot %s, timeline %d, replay %s\n", p.Node, p.Slot, p.Timeline, p.ReplayLSN)
				}
				e.Out.Printf("Services: %v\n", report.Services)
				if report.Archive != "" {
					e.Out.Printf("Fence journal archive: %s\n", report.Archive)
				}
				if verify {
					e.Out.Printf("Automatic renewals: %d/3\n", report.AutomaticRenewals)
				}
			}
			return recoveryErr
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "restore the journaled setting and renew the writer lease")
	cmd.Flags().BoolVar(&verify, "verify", false, "observe three automatic renewals after recovery")
	cmd.Flags().StringVar(&confirm, "confirm", "", "exact enrolled writer name, required with --apply")
	return cmd
}
