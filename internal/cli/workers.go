package cli

import (
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/qabas1/qabas1-cli/internal/compose"
	"github.com/qabas1/qabas1-cli/internal/exitcode"
	"github.com/qabas1/qabas1-cli/internal/state"
	"github.com/spf13/cobra"
)

type workerPoolStatus struct {
	compose.WorkerPool
	State  string `json:"state"`
	Health string `json:"health"`
}

func newWorkersCmd(f *flags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "workers",
		Short: "Discover and operate configured worker pools",
		Long:  "Read the installed worker pool catalog and operate a pool by its stable pool ID.",
	}
	cmd.AddCommand(newWorkersListCmd(f), newWorkersStatusCmd(f))
	for _, action := range []string{"start", "stop", "restart"} {
		cmd.AddCommand(newWorkersControlCmd(f, action))
	}
	return cmd
}

func newWorkersListCmd(f *flags) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List configured worker pools and workload assignments",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e := load(f)
			manifest, err := readWorkerPools(e)
			if err != nil {
				return err
			}
			if f.JSON {
				return e.Out.Encode(manifest)
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "POOL\tSERVICE\tCONTRACT\tCLASS\tWORKLOADS\tREPLICAS")
			for _, pool := range manifest.Pools {
				fmt.Fprintf(w, "%s\t%s\tv%d\t%s\t%s\t%d\n", pool.PoolID, pool.Service,
					pool.RuntimeContractVersion, poolClass(pool), workloadList(pool.Workloads), pool.Replicas)
			}
			return w.Flush()
		},
	}
}

func newWorkersStatusCmd(f *flags) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show worker pool service state and health",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e := load(f)
			manifest, err := readWorkerPools(e)
			if err != nil {
				return err
			}
			st, err := state.Load(e.Paths)
			if err != nil {
				return err
			}
			live := map[string]compose.ServiceStatus{}
			rt := newRuntime()
			dockerAvailable := rt.Available()
			if st.Installed() && dockerAvailable {
				rows, listErr := rt.ServiceList(e.Paths, compose.EnvForInstalledRelease(e.Paths, st.CurrentRelease), st.CurrentRelease)
				if listErr != nil {
					return listErr
				}
				for _, row := range rows {
					live[row.Service] = row
				}
			}
			statuses := make([]workerPoolStatus, 0, len(manifest.Pools))
			for _, pool := range manifest.Pools {
				row, ok := live[pool.Service]
				state := "unknown"
				if !st.Installed() {
					state = "not-installed"
				} else if dockerAvailable {
					state = "not-running"
				}
				item := workerPoolStatus{WorkerPool: pool, State: state, Health: "-"}
				if ok {
					item.State = row.State
					item.Health = row.Health
				}
				statuses = append(statuses, item)
			}
			if f.JSON {
				return e.Out.Encode(statuses)
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "POOL\tSERVICE\tSTATE\tHEALTH\tWORKLOADS")
			for _, item := range statuses {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", item.PoolID, item.Service, item.State, item.Health, workloadList(item.Workloads))
			}
			return w.Flush()
		},
	}
}

func newWorkersControlCmd(f *flags, action string) *cobra.Command {
	return &cobra.Command{
		Use:   action + " <pool-id>",
		Short: strings.ToUpper(action[:1]) + action[1:] + " one configured worker pool",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			e := load(f)
			manifest, err := readWorkerPools(e)
			if err != nil {
				return err
			}
			pool, ok := compose.WorkerPoolByID(manifest.Pools, args[0])
			if !ok {
				return exitcode.New(exitcode.InvalidInput, "unknown worker pool %q", args[0])
			}
			return runServiceControl(f, serviceControl{
				action: action, service: pool.Service,
				// `compose start` reuses a stopped container's old network ID. If a
				// deploy recreated the network, that container cannot start; `up`
				// reconciles it against the current Compose network instead.
				reconcileStart: action == "start",
			})
		},
	}
}

func readWorkerPools(e *env) (compose.WorkerPoolsManifest, error) {
	raw, err := os.ReadFile(e.Paths.WorkerPoolsFile())
	if os.IsNotExist(err) {
		return compose.WorkerPoolsManifest{}, exitcode.NewHint(exitcode.InvalidInput,
			"run `sudo qabas upgrade` to install the worker pool catalog from qabas1-deploy",
			"this deployment does not have an installed worker pool catalog")
	}
	if err != nil {
		return compose.WorkerPoolsManifest{}, err
	}
	return compose.ParseWorkerPools(raw)
}

func poolClass(pool compose.WorkerPool) string {
	if pool.PoolClass == nil || *pool.PoolClass == "" {
		return "mixed"
	}
	return *pool.PoolClass
}

func workloadList(workloads []string) string {
	if len(workloads) == 0 {
		return "n/a"
	}
	return strings.Join(workloads, ",")
}
