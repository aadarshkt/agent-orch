package main

// orch hunt: submit a hunt file, follow it, and print its report.
//
//	orch hunt examples/hunts/toy/hunt.yaml --follow
//	orch hunt status <hunt-id>
//	orch hunt report <hunt-id> [--json]

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/spf13/cobra"

	"github.com/aadarshkt/agent-orch/backend/internal/api"
	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/hunt"
)

func huntCmd() *cobra.Command {
	var follow, dryRun bool
	cmd := &cobra.Command{
		Use:   "hunt <hunt.yaml>",
		Short: "Submit a vulnerability hunt (and with --follow, print its report when it finishes)",
		Long: "Validate a hunt file locally (a relative target repo resolves against the file),\n" +
			"then POST /hunts. The hunt runs its hunt experiment, dedups the findings into\n" +
			"issues, verifies each with a PoC, and writes a report.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			spec, err := config.LoadHunt(args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if dryRun {
				fmt.Fprintf(out, "%s: %d focuses, %d hunt trials, up to %d verified issues\n",
					spec.Name, len(spec.Focuses), spec.HuntTrials(), spec.MaxVerified())
				return nil
			}
			raw, err := json.Marshal(spec)
			if err != nil {
				return err
			}
			var specMap map[string]any
			if err := json.Unmarshal(raw, &specMap); err != nil {
				return err
			}
			var created api.HuntOut
			if err := callAPI(cmd.Context(), http.MethodPost, "/hunts", api.SubmitHuntRequest{Spec: specMap}, &created); err != nil {
				return err
			}
			fmt.Fprintf(out, "submitted hunt %s: %s\n", created.Name, created.ID)
			if !follow {
				fmt.Fprintf(out, "follow it with: orch hunt status %s\n", created.ID)
				return nil
			}
			return followHunt(cmd.Context(), out, created.ID.String())
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "print progress until the hunt finishes, then its report")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "validate the file and print what it would run, without submitting")
	cmd.AddCommand(huntStatusCmd(), huntReportCmd())
	return cmd
}

func huntStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status <hunt-id>",
		Short: "Print a hunt's phase, its experiments' counts and its issues",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			h, err := getHunt(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			printHuntStatus(cmd.OutOrStdout(), h)
			return nil
		},
	}
}

func huntReportCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "report <hunt-id>",
		Short: "Print a finished hunt's report",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			h, err := getHunt(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return printHuntReport(cmd.OutOrStdout(), h, asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the report as JSON")
	return cmd
}

func getHunt(ctx context.Context, id string) (api.HuntDetail, error) {
	var h api.HuntDetail
	err := callAPI(ctx, http.MethodGet, "/hunts/"+url.PathEscape(id), nil, &h)
	return h, err
}

func huntActive(phase string) bool { return phase == hunt.PhaseHunting || phase == hunt.PhaseVerifying }

func followHunt(ctx context.Context, out io.Writer, id string) error {
	last := ""
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		h, err := getHunt(ctx, id)
		if err != nil {
			return err
		}
		if line := huntProgress(h); line != last {
			fmt.Fprintf(out, "%s  %s\n", time.Now().Format("15:04:05"), line)
			last = line
		}
		if !huntActive(h.Phase) {
			fmt.Fprintln(out)
			if h.Phase != hunt.PhaseDone {
				printHuntStatus(out, h)
				if h.Error != nil {
					return errors.New(*h.Error)
				}
				return nil
			}
			return printHuntReport(out, h, false)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func huntProgress(h api.HuntDetail) string {
	line := h.Phase
	if h.Hunt != nil {
		line += "  hunt: " + formatCounts(h.Hunt.Counts)
	}
	if h.Verify != nil {
		line += "  verify: " + formatCounts(h.Verify.Counts)
	}
	return line
}

func printHuntStatus(w io.Writer, h api.HuntDetail) {
	fmt.Fprintf(w, "%s  %s  %s\n", h.Name, h.ID, h.Phase)
	if h.Error != nil {
		fmt.Fprintf(w, "  error: %s\n", *h.Error)
	}
	if h.Hunt != nil {
		fmt.Fprintf(w, "  hunt experiment %s: %s, $%s\n", h.Hunt.ID, formatCounts(h.Hunt.Counts), money(h.Hunt.CostUSD))
	}
	if h.Verify != nil {
		fmt.Fprintf(w, "  verify experiment %s: %s, $%s\n", h.Verify.ID, formatCounts(h.Verify.Counts), money(h.Verify.CostUSD))
	}
	for _, i := range h.Issues {
		fmt.Fprintf(w, "  issue %d  %-12s %s:%d-%d  %s\n", i.Ordinal, i.Status, i.File, i.StartLine, i.EndLine, i.Title)
	}
	if h.Phase == hunt.PhaseDone {
		fmt.Fprintf(w, "report: orch hunt report %s\n", h.ID)
	}
}

func printHuntReport(w io.Writer, h api.HuntDetail, asJSON bool) error {
	if len(h.Report) == 0 || string(h.Report) == "null" {
		return fmt.Errorf("hunt %s is %s: no report yet", h.ID, h.Phase)
	}
	if asJSON {
		_, err := fmt.Fprintln(w, string(h.Report))
		return err
	}
	var r hunt.Report
	if err := json.Unmarshal(h.Report, &r); err != nil {
		return fmt.Errorf("report: %w", err)
	}
	r.Render(w)
	return nil
}
