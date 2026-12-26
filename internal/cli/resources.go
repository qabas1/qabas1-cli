package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"github.com/qabas1/qabas1-cli/internal/compose"
	"github.com/qabas1/qabas1-cli/internal/exitcode"
	"github.com/qabas1/qabas1-cli/internal/nodestack"
	"github.com/qabas1/qabas1-cli/internal/state"
	"github.com/spf13/cobra"
)

func newResourcesCmd(f *flags) *cobra.Command {
	var interval int
	var watch bool
	var service string
	var project string
	var throttleThreshold float64
	var cpuPressureThreshold float64
	var memoryPressureThreshold float64
	var ioPressureThreshold float64

	cmd := &cobra.Command{
		Use:     "resources",
		Short:   "Show live host and container resource use",
		Long:    "Read-only host and container resource diagnostics, including CPU quotas, shares, pressure, memory, and policy compliance.",
		Example: "  qabas resources\n  qabas resources --watch --interval 30\n  qabas resources --service api --json\n  qabas resources policy\n  qabas resources verify --json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e := load(f)
			settings := resourceSettings(e.Paths.EnvCompose())
			if !cmd.Flags().Changed("interval") {
				interval = settings.interval
			}
			if !cmd.Flags().Changed("throttle-threshold") {
				throttleThreshold = settings.throttle
			}
			if !cmd.Flags().Changed("cpu-pressure-threshold") {
				cpuPressureThreshold = settings.cpuPressure
			}
			if !cmd.Flags().Changed("memory-pressure-threshold") {
				memoryPressureThreshold = settings.memoryPressure
			}
			if !cmd.Flags().Changed("io-pressure-threshold") {
				ioPressureThreshold = settings.ioPressure
			}
			if interval < 1 || interval > 3600 {
				return exitcode.New(exitcode.InvalidInput, "sampling interval must be between 1 and 3600 seconds")
			}
			return runResourceVerifier(cmdContext(cmd), f, cmd, "", resourceFlags(interval, watch, service, project, throttleThreshold, cpuPressureThreshold, memoryPressureThreshold, ioPressureThreshold))
		},
	}
	cmd.Flags().IntVar(&interval, "interval", 10, "sampling interval in seconds")
	cmd.Flags().BoolVar(&watch, "watch", false, "refresh continuously until interrupted")
	cmd.Flags().StringVar(&service, "service", "", "filter to a Compose service")
	cmd.Flags().StringVar(&project, "project", "", "filter to a Compose project (default: qabasone)")
	cmd.Flags().Float64Var(&throttleThreshold, "throttle-threshold", 5, "throttled-period warning threshold percent")
	cmd.Flags().Float64Var(&cpuPressureThreshold, "cpu-pressure-threshold", 10, "CPU pressure warning threshold percent")
	cmd.Flags().Float64Var(&memoryPressureThreshold, "memory-pressure-threshold", 10, "memory pressure warning threshold percent")
	cmd.Flags().Float64Var(&ioPressureThreshold, "io-pressure-threshold", 10, "I/O pressure warning threshold percent")
	cmd.AddCommand(newResourceModeCmd(f, "policy", "Show effective CPU and memory policy from the active Compose configuration"),
		newResourceModeCmd(f, "verify", "Compare running containers with the active resource policy"))
	return cmd
}

type resourceDiagnosticSettings struct {
	interval       int
	throttle       float64
	cpuPressure    float64
	memoryPressure float64
	ioPressure     float64
}

func resourceSettings(path string) resourceDiagnosticSettings {
	settings := resourceDiagnosticSettings{interval: 10, throttle: 5, cpuPressure: 10, memoryPressure: 10, ioPressure: 10}
	b, err := os.ReadFile(path)
	if err != nil {
		return settings
	}
	env := nodestack.ParseEnv(b)
	if n, err := strconv.Atoi(env["QABAS_RESOURCE_SAMPLE_INTERVAL"]); err == nil && n > 0 {
		settings.interval = n
	}
	for key, target := range map[string]*float64{
		"QABAS_RESOURCE_THROTTLE_THRESHOLD":        &settings.throttle,
		"QABAS_RESOURCE_CPU_PRESSURE_THRESHOLD":    &settings.cpuPressure,
		"QABAS_RESOURCE_MEMORY_PRESSURE_THRESHOLD": &settings.memoryPressure,
		"QABAS_RESOURCE_IO_PRESSURE_THRESHOLD":     &settings.ioPressure,
	} {
		if n, err := strconv.ParseFloat(env[key], 64); err == nil && n >= 0 && n <= 100 {
			*target = n
		}
	}
	return settings
}

func resourceFlags(interval int, watch bool, service, project string, throttle, cpu, memory, io float64) []string {
	args := []string{"--interval", strconv.Itoa(interval)}
	if watch {
		args = append(args, "--watch")
	}
	if service != "" {
		args = append(args, "--service", service)
	}
	if project != "" {
		args = append(args, "--project", project)
	}
	args = append(args, "--throttle-threshold", strconv.FormatFloat(throttle, 'f', -1, 64),
		"--cpu-pressure-threshold", strconv.FormatFloat(cpu, 'f', -1, 64),
		"--memory-pressure-threshold", strconv.FormatFloat(memory, 'f', -1, 64),
		"--io-pressure-threshold", strconv.FormatFloat(io, 'f', -1, 64))
	return args
}

func newResourceModeCmd(f *flags, mode, short string) *cobra.Command {
	var service string
	var project string
	cmd := &cobra.Command{
		Use:   mode,
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			call := []string{mode}
			if service != "" {
				call = append(call, "--service", service)
			}
			if project != "" {
				call = append(call, "--project", project)
			}
			if f.JSON {
				call = append(call, "--json")
			}
			return runResourceVerifier(cmdContext(cmd), f, cmd, mode, call[1:])
		},
	}
	cmd.Flags().StringVar(&service, "service", "", "filter to a Compose service")
	cmd.Flags().StringVar(&project, "project", "", "filter to a Compose project (default: qabasone)")
	return cmd
}

func runResourceVerifier(ctx context.Context, f *flags, cmd *cobra.Command, mode string, args []string) error {
	if runtime.GOOS != "linux" {
		return exitcode.NewHint(exitcode.Compatibility, "run this command on the Debian Docker host", "resource verifier requires Linux cgroup v2")
	}
	e := load(f)
	path := e.Paths.ResourceVerifierFile()
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return exitcode.NewHint(exitcode.Compatibility, "run `sudo qabas upgrade` to install the deployment resource verifier; `qabas top` remains available", "this deployment bundle predates resource diagnostics")
		}
		return exitcode.Wrap(exitcode.Generic, err)
	}
	st, err := state.Load(e.Paths)
	if err != nil {
		return err
	}
	env := compose.EnvForInstalledRelease(e.Paths, st.CurrentRelease)
	env = append(env, "QABAS_CONFIG_DIR="+e.Paths.ConfigDir)
	env = setResourceEnv(env, "QABAS_COMPOSE_PROJECT_NAME", compose.ProjectName)
	for key, value := range resourceEnv(e.Paths.EnvCompose()) {
		if strings.HasPrefix(key, "QABAS_RESOURCE_") {
			env = setResourceEnv(env, key, value)
		}
	}
	call := append([]string(nil), args...)
	if f.JSON && mode == "" {
		call = append(call, "--json")
	}
	process := exec.CommandContext(ctx, path, call...)
	process.Dir = e.Paths.ComposeDir()
	process.Env = env
	process.Stdout = cmd.OutOrStdout()
	process.Stderr = cmd.ErrOrStderr()
	if err := process.Run(); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			switch exit.ExitCode() {
			case 1:
				return exitcode.New(exitcode.Generic, "resource policy violations detected")
			case 2:
				return exitcode.New(exitcode.InvalidInput, "resource diagnostics could not complete")
			default:
				return exitcode.New(exitcode.Generic, "resource verifier exited with status %d", exit.ExitCode())
			}
		}
		return fmt.Errorf("run resource verifier: %s", strings.TrimSpace(err.Error()))
	}
	return nil
}

func resourceEnv(path string) map[string]string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return nodestack.ParseEnv(b)
}

func setResourceEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, item := range env {
		if !strings.HasPrefix(item, prefix) {
			out = append(out, item)
		}
	}
	return append(out, prefix+value)
}
