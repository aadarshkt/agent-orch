// Command orch is the command line for running experiments.
//
//	orch validate examples/hello/experiment.yaml
//	orch run examples/hello/experiment.yaml
//	orch status <experiment-id>
//	orch logs <trial-id>
//	orch compare <experiment-a> <experiment-b>
//	orch admin migrate
//	orch admin bootstrap <tenant-slug> <email>
//
// It talks to the API at ORCH_API_URL with ORCH_API_KEY; admin commands talk
// to the database (DATABASE_URL) directly. From backend/: `go run ./cmd/orch
// ...`, or build it once with `go build -o bin/ ./cmd/...`.
//
// Exit codes: 2 for an invalid experiment file, 3 for a command that isn't
// built yet.
package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/joho/godotenv"
	"github.com/spf13/cobra"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

func main() {
	_ = godotenv.Load()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := rootCmd().ExecuteContext(ctx)
	stop()
	var cfgErr *config.Error
	switch {
	case err == nil:
	case errors.As(err, &cfgErr):
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	case errors.Is(err, todo.ErrNotBuilt):
		fmt.Fprintln(os.Stderr, "not built yet:", err)
		os.Exit(3)
	default:
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// apiURL is where the API is; commands that call it build on this.
func apiURL() string {
	if url := os.Getenv("ORCH_API_URL"); url != "" {
		return strings.TrimRight(url, "/")
	}
	return "http://localhost:8010"
}

func rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "orch",
		Short:         "Run agent experiments on agent-orch",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(validateCmd(), runCmd(), statusCmd(), logsCmd(), compareCmd(), adminCmd())
	return root
}

// load reads an experiment file and its tasks.
func load(path string) (*config.ExperimentSpec, []config.TaskSpec, error) {
	spec, err := config.LoadExperiment(path)
	if err != nil {
		return nil, nil, err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	tasks, err := config.LoadTasks(spec, filepath.Dir(abs))
	if err != nil {
		return nil, nil, err
	}
	return spec, tasks, nil
}

func validateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "validate <experiment.yaml>",
		Short: "Check an experiment file and its tasks without submitting anything",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			spec, tasks, err := load(args[0])
			if err != nil {
				return err
			}
			variants := 0
			for _, agent := range spec.Agents {
				variants += len(agent.Models)
			}
			total := len(tasks) * variants * spec.Seeds
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "%s: %d tasks x %d agent/model variants x %d seeds = %d trials\n",
				spec.Name, len(tasks), variants, spec.Seeds, total)
			if spec.Budget.PerTrialUSD != nil {
				fmt.Fprintf(out, "worst-case cost: $%s\n", money(float64(total)**spec.Budget.PerTrialUSD))
			}
			return nil
		},
	}
}

// money formats like Python's f"{x:,.2f}": 12,345.60.
func money(x float64) string {
	s := fmt.Sprintf("%.2f", math.Abs(x))
	whole, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	sign := ""
	if x < 0 {
		sign = "-"
	}
	return sign + b.String() + "." + frac
}

func runCmd() *cobra.Command {
	var follow bool
	cmd := &cobra.Command{
		Use:   "run <experiment.yaml>",
		Short: "Validate locally, then submit the experiment",
		Long: "Validate locally, then POST /experiments with the spec and its tasks, sending\n" +
			"ORCH_API_KEY as the bearer token. With --follow, print status counts until the\n" +
			"experiment finishes.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return todo.Step(2)
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "print status counts until the experiment finishes")
	return cmd
}

func statusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status <experiment-id>",
		Short: "Print an experiment's status counts (and pass rates, from step 6)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return todo.Step(2)
		},
	}
}

func logsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logs <trial-id>",
		Short: "Stream /trials/{id}/events until the trial ends",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return todo.Step(9)
		},
	}
}

func compareCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "compare <experiment-a> <experiment-b>",
		Short: "Per-task pass rates side by side, matched on fingerprint where possible",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return todo.Later("orch compare")
		},
	}
}

func adminCmd() *cobra.Command {
	admin := &cobra.Command{
		Use:   "admin",
		Short: "Operator commands that talk to the database directly",
	}
	admin.AddCommand(
		&cobra.Command{
			Use:   "migrate",
			Short: "Bring the database schema (DATABASE_URL) to the latest migration",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := db.Migrate(cmd.Context(), db.URL()); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "database schema is up to date")
				return nil
			},
		},
		&cobra.Command{
			Use:   "bootstrap <tenant-slug> <email>",
			Short: "Create a tenant, its owner and a first API key; print the key once",
			Long: "In one transaction, create the tenant, the user, an owner membership and an\n" +
				"API key, then print the plaintext key once.",
			Args: cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				return todo.Step(1)
			},
		},
	)
	return admin
}
