package main

// orch admin evals-sync: benchmark metadata for the eval views
// (migration 00005_evals.sql) from benchmarks/*/target.yaml.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
)

// benchTarget is the part of a target.yaml the eval views use.
type benchTarget struct {
	Name             string   `yaml:"name"`
	RepoPath         string   `yaml:"repo_path"`
	Upstream         string   `yaml:"upstream"`
	Advisory         string   `yaml:"advisory"`
	CVE              string   `yaml:"cve"`
	CWE              []string `yaml:"cwe"`
	Severity         string   `yaml:"severity"`
	Language         string   `yaml:"language"`
	Synthetic        bool     `yaml:"synthetic"`
	Difficulty       string   `yaml:"difficulty"`
	VulnerableCommit string   `yaml:"vulnerable_commit"`
	FixedCommit      string   `yaml:"fixed_commit"`
	Bug              struct {
		File      string   `yaml:"file"`
		Functions []string `yaml:"functions"`
		Summary   string   `yaml:"summary"`
	} `yaml:"bug"`
	FirstPublic struct {
		Date     string `yaml:"date"`
		Evidence string `yaml:"evidence"`
	} `yaml:"first_public"`
	Models []struct {
		ID       string `yaml:"id"`
		Cutoff   string `yaml:"cutoff"` // a date, or "unknown"
		Released string `yaml:"released"`
		Source   string `yaml:"source"`
		Valid    *bool  `yaml:"valid"`
	} `yaml:"models"`
}

// date parses YYYY-MM-DD; anything else ("unknown", empty) is nil.
func date(s string) *time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return nil
	}
	return &t
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func evalsSyncCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "evals-sync [benchmarks-dir]",
		Short: "Load benchmarks/*/target.yaml into the eval tables (targets, and which models count on them)",
		Long: "Reads every target.yaml under the directory (default: benchmarks) and replaces\n" +
			"evals_targets and evals_target_models with what they say. Runs are matched to a\n" +
			"target by the repo path in their swarm file (repo_path in target.yaml).",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "benchmarks"
			if len(args) == 1 {
				dir = args[0]
			}
			paths, err := filepath.Glob(filepath.Join(dir, "*", "target.yaml"))
			if err != nil {
				return err
			}
			if len(paths) == 0 {
				return fmt.Errorf("no target.yaml under %s", dir)
			}
			sort.Strings(paths)
			var targets []benchTarget
			for _, p := range paths {
				data, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				var t benchTarget
				if err := yaml.Unmarshal(data, &t); err != nil {
					return fmt.Errorf("%s: %w", p, err)
				}
				if t.Name == "" || t.RepoPath == "" {
					return fmt.Errorf("%s: name and repo_path are required", p)
				}
				targets = append(targets, t)
			}

			ctx := cmd.Context()
			pool, err := db.Open(ctx, db.URL())
			if err != nil {
				return err
			}
			defer pool.Close()
			return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				// Replace, so a removed target.yaml leaves no stale row.
				if _, err := tx.Exec(ctx, `DELETE FROM evals_targets`); err != nil {
					return err
				}
				for _, t := range targets {
					if t.CWE == nil {
						t.CWE = []string{}
					}
					if t.Bug.Functions == nil {
						t.Bug.Functions = []string{}
					}
					if _, err := tx.Exec(ctx, `INSERT INTO evals_targets
						(name, repo_path, upstream, advisory, cve, cwe, severity, language, synthetic, difficulty,
						 bug_file, bug_functions, bug_summary, vulnerable_commit, fixed_commit, first_public, first_public_url)
						VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)`,
						t.Name, t.RepoPath, nullable(t.Upstream), nullable(t.Advisory), nullable(t.CVE), t.CWE,
						nullable(t.Severity), nullable(t.Language), t.Synthetic, nullable(t.Difficulty),
						nullable(t.Bug.File), t.Bug.Functions, nullable(t.Bug.Summary),
						nullable(t.VulnerableCommit), nullable(t.FixedCommit),
						date(t.FirstPublic.Date), nullable(t.FirstPublic.Evidence)); err != nil {
						return fmt.Errorf("target %s: %w", t.Name, err)
					}
					for _, m := range t.Models {
						if m.ID == "" {
							return fmt.Errorf("target %s: a model without an id", t.Name)
						}
						if _, err := tx.Exec(ctx, `INSERT INTO evals_target_models
							(target, model, cutoff, released, source, valid) VALUES ($1,$2,$3,$4,$5,$6)`,
							t.Name, m.ID, date(m.Cutoff), date(m.Released), nullable(m.Source), m.Valid); err != nil {
							return fmt.Errorf("target %s model %s: %w", t.Name, m.ID, err)
						}
					}
					fmt.Fprintf(cmd.OutOrStdout(), "%-14s %s  (%d models)\n", t.Name, t.RepoPath, len(t.Models))
				}
				return nil
			})
		},
	}
}
