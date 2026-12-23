package main

// orch swarm: run a security swarm and read its report.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/aadarshkt/agent-orch/backend/internal/api"
	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/offpeak"
	"github.com/aadarshkt/agent-orch/backend/internal/swarm"
)

func swarmCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "swarm",
		Short: "Run security swarms: many agents auditing one repository",
	}
	var follow bool
	run := &cobra.Command{
		Use:   "run <swarm.yaml>",
		Short: "Submit a swarm; it moves through discover, verify and replay on its own",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			spec, err := config.LoadSwarm(args[0])
			if err != nil {
				return err
			}
			return runSwarm(cmd, spec, follow)
		},
	}
	run.Flags().BoolVarP(&follow, "follow", "f", false, "wait for the swarm to finish, printing its progress")

	status := &cobra.Command{
		Use:   "status <swarm-id>",
		Short: "Show a swarm's phase and progress",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := getSwarm(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			printSwarmStatus(cmd.OutOrStdout(), d)
			return nil
		},
	}
	var asJSON bool
	report := &cobra.Command{
		Use:   "report <swarm-id>",
		Short: "Print a swarm's findings, verdicts and costs",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := getSwarm(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(d)
			}
			printSwarmReport(cmd.OutOrStdout(), d)
			return nil
		},
	}
	report.Flags().BoolVar(&asJSON, "json", false, "print the report as JSON")

	cancel := &cobra.Command{
		Use:   "cancel <swarm-id>",
		Short: "Cancel a swarm's running phase",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var d swarm.Detail
			if err := callAPI(cmd.Context(), http.MethodPost, "/swarms/"+url.PathEscape(args[0])+"/cancel", nil, &d); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", d.Name, d.Phase)
			return nil
		},
	}
	cmd.AddCommand(run, status, report, cancel)
	return cmd
}

func runSwarm(cmd *cobra.Command, spec *config.SwarmSpec, follow bool) error {
	raw, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	var specMap map[string]any
	if err := json.Unmarshal(raw, &specMap); err != nil {
		return err
	}
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	var created swarm.Detail
	if err := callAPI(ctx, http.MethodPost, "/swarms", api.CreateSwarmRequest{Spec: specMap}, &created); err != nil {
		return err
	}
	fmt.Fprintf(out, "submitted swarm %s: %s\n", created.Name, created.ID)
	fmt.Fprintf(out, "  %d scopes x %d replicas = %d discovery trials\n", len(spec.Scopes), spec.Replicas, spec.DiscoveryTrials())
	if !follow {
		fmt.Fprintf(out, "follow it with: orch swarm status %s  (or the Swarms page of the web UI)\n", created.ID)
		return nil
	}
	last := ""
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		d, err := getSwarm(ctx, created.ID.String())
		if err != nil {
			return err
		}
		if line := progressLine(d); line != last {
			fmt.Fprintf(out, "%s  %s\n", time.Now().Format("15:04:05"), line)
			last = line
		}
		if !swarm.Active(d.Phase) {
			fmt.Fprintln(out)
			printSwarmReport(out, d)
			if d.Phase == swarm.PhaseFailed {
				return errors.New("the swarm failed")
			}
			return nil
		}
	}
}

func getSwarm(ctx context.Context, id string) (swarm.Detail, error) {
	var d swarm.Detail
	err := callAPI(ctx, http.MethodGet, "/swarms/"+url.PathEscape(id), nil, &d)
	return d, err
}

func progressLine(d swarm.Detail) string {
	line := "phase " + d.Phase
	for _, e := range d.Experiments {
		if e.Phase == d.Phase {
			line += fmt.Sprintf("  trials %d/%d done", e.Trials-e.Active, e.Trials)
		}
	}
	return line + fmt.Sprintf("  findings %d  groups %d  confirmed %d  $%.2f", d.Findings, d.GroupCount, d.Confirmed, d.CostUSD)
}

func printSwarmStatus(w io.Writer, d swarm.Detail) {
	fmt.Fprintf(w, "%s  %s\n", d.Name, d.ID)
	fmt.Fprintf(w, "target  %s @ %s", d.Repo, d.Commit)
	if d.FixedCommit != "" {
		fmt.Fprintf(w, "  (fixed at %s)", d.FixedCommit)
	}
	fmt.Fprintf(w, "\nphase   %s\n", d.Phase)
	if d.Error != nil {
		fmt.Fprintf(w, "error   %s\n", *d.Error)
	}
	for _, e := range d.Experiments {
		fmt.Fprintf(w, "  %-9s %-9s %3d trials  %3d active  %3d succeeded  %3d failed  $%.2f  (%s)\n",
			e.Phase, e.Status, e.Trials, e.Active, e.Succeeded, e.Failed, e.CostUSD, e.ID)
	}
	for _, warning := range d.Warnings {
		fmt.Fprintf(w, "WARNING %s\n", warning)
	}
}

func printSwarmReport(w io.Writer, d swarm.Detail) {
	printSwarmStatus(w, d)
	st := d.Stats
	fmt.Fprintf(w, "\nfindings %d -> %d distinct, %d with a PoC, %d confirmed", st.Findings, st.Groups, st.WithPoC, st.Confirmed)
	if st.FalsePositives != nil {
		fmt.Fprintf(w, ", %d unconfirmed (false positives)", *st.FalsePositives)
	}
	fmt.Fprintf(w, "\ncost     $%.2f", st.CostUSD)
	if st.CostPerConfirmed != nil {
		fmt.Fprintf(w, " ($%.2f per confirmed finding)", *st.CostPerConfirmed)
	}
	fmt.Fprintf(w, "\ncalls    %d model calls, %d at peak rates", st.Calls, st.PeakCalls)
	if st.PeakCalls > 0 {
		fmt.Fprintf(w, " (DeepSeek peak: %s)", offpeak.Describe)
	}
	fmt.Fprintln(w)
	if st.KnownVulnFound != nil {
		verdict := "NOT found"
		if *st.KnownVulnFound {
			verdict = "FOUND (a confirmed PoC stops working at the fix)"
		}
		fmt.Fprintf(w, "known vulnerability: %s\n", verdict)
	}
	if len(d.Groups) == 0 {
		return
	}
	fmt.Fprintln(w)
	for _, g := range d.Groups {
		loc := g.File
		if g.LineStart != nil {
			loc += fmt.Sprintf(":%d", *g.LineStart)
			if g.LineEnd != nil && *g.LineEnd != *g.LineStart {
				loc += fmt.Sprintf("-%d", *g.LineEnd)
			}
		}
		fmt.Fprintf(w, "[%s] %s  %s  %s  (%dx, %s)\n", strings.ToUpper(g.Verdict), g.Title, g.CWE, loc,
			g.Reports, strings.Join(g.Scopes, ","))
	}
}
