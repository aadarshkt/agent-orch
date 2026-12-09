package hunt

// The report is a finished hunt's answer: did it find the known bug (for a
// benchmark), what the funnel from raw findings to confirmed issues looked
// like, every issue with its evidence, every hunter with what it
// contributed, and the cost. It is built once, when the hunt finishes, from
// rows alone, and stored as hunts.report.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/aadarshkt/agent-orch/backend/internal/config"
	"github.com/aadarshkt/agent-orch/backend/internal/db"
)

type Report struct {
	Name      string           `json:"name"`
	Target    ReportTarget     `json:"target"`
	Benchmark *BenchmarkResult `json:"benchmark,omitempty"`
	Funnel    Funnel           `json:"funnel"`
	// OtherConfirmed counts confirmed issues that aren't the benchmark's
	// bug. They may be real new bugs: review them by hand, don't count them
	// as false positives.
	OtherConfirmed int         `json:"other_confirmed"`
	Cost           Cost        `json:"cost"`
	Issues         []IssueRow  `json:"issues"`
	Hunters        []HunterRow `json:"hunters"`
}

type ReportTarget struct {
	Repo string `json:"repo"`
	Ref  string `json:"ref"`
}

type BenchmarkResult struct {
	ID       string `json:"id"`
	FixedRef string `json:"fixed_ref"`
	// Found is "proved" (a PoC fired on the vulnerable build and never on
	// the fix), "located" (an issue sits where the bug is, unproved) or
	// "missed".
	Found string `json:"found"`
	// Issue is the matching issue's ordinal, when there is one.
	Issue      *int `json:"issue,omitempty"`
	LocatedBy  int  `json:"located_by"`  // hunters (trials) that reported it
	HuntTrials int  `json:"hunt_trials"` // out of
	VulnFired  int  `json:"vuln_fired"`  // PoC runs that fired on the vulnerable build
	VulnRuns   int  `json:"vuln_runs"`   // of these
	FixedFired int  `json:"fixed_fired"` // and on the fix
	FixedRuns  int  `json:"fixed_runs"`  // of these
}

type Funnel struct {
	HuntTrials        int            `json:"hunt_trials"`
	HuntTrialsFailed  map[string]int `json:"hunt_trials_failed"` // by failure kind
	FilesRejected     int            `json:"files_rejected"`     // findings files refused whole, or missing
	Findings          int            `json:"findings"`           // kept by the parser
	FindingsRejected  int            `json:"findings_rejected"`  // dropped one by one
	Issues            int            `json:"issues"`
	Verified          int            `json:"verified"` // issues sent to a verifier
	Confirmed         int            `json:"confirmed"`
	Flaky             int            `json:"flaky"` // confirmed, but not on every run
	Rejected          int            `json:"rejected"`
	UnverifiableAgent int            `json:"unverifiable_agent"`
	UnverifiableInfra int            `json:"unverifiable_infra"`
	Skipped           int            `json:"skipped"` // over the verify budget
}

type Cost struct {
	HuntUSD   float64 `json:"hunt_usd"`
	VerifyUSD float64 `json:"verify_usd"`
	TotalUSD  float64 `json:"total_usd"`
	// PerConfirmedUSD is the whole hunt's cost over its confirmed issues;
	// nil when none was confirmed.
	PerConfirmedUSD *float64 `json:"per_confirmed_usd"`
}

type IssueRow struct {
	Ordinal        int        `json:"ordinal"`
	Title          string     `json:"title"`
	CWE            string     `json:"cwe"`
	Family         string     `json:"family"`
	File           string     `json:"file"`
	StartLine      int        `json:"start_line"`
	EndLine        int        `json:"end_line"`
	Function       string     `json:"function,omitempty"`
	Severity       string     `json:"severity,omitempty"`
	Findings       int        `json:"findings"`
	Hunters        int        `json:"hunters"`
	Status         string     `json:"status"`
	Cause          string     `json:"cause,omitempty"`
	Reason         string     `json:"reason,omitempty"`
	Flaky          bool       `json:"flaky,omitempty"`
	OracleKind     string     `json:"oracle_kind,omitempty"`
	OracleFrame    string     `json:"oracle_frame,omitempty"` // function file:line
	PoCInput       string     `json:"poc_input,omitempty"`    // name and sha256
	BenchmarkMatch string     `json:"benchmark_match"`
	VerifyTrialID  *uuid.UUID `json:"verify_trial_id,omitempty"`
	// FoundBy is the hunt trials that reported it: `orch logs` on one shows
	// how it was found.
	FoundBy []uuid.UUID `json:"found_by"`

	verdict map[string]any // the PoC grader's details, for the benchmark's run counts
}

type HunterRow struct {
	TrialID     uuid.UUID `json:"trial_id"`
	Focus       string    `json:"focus"`
	Agent       string    `json:"agent"`
	Model       string    `json:"model"`
	Seed        int       `json:"seed"`
	Status      string    `json:"status"`
	FailureKind string    `json:"failure_kind,omitempty"`
	Findings    int       `json:"findings"`
	Rejected    int       `json:"rejected"`
	FileError   string    `json:"file_error,omitempty"`
	// Confirmed is how many of its findings ended in a confirmed issue.
	Confirmed int     `json:"confirmed"`
	CostUSD   float64 `json:"cost_usd"`
}

// BuildReport summarizes a hunt from its rows.
func BuildReport(ctx context.Context, tx pgx.Tx, h db.Hunt, spec *config.HuntSpec) (Report, error) {
	r := Report{
		Name:    spec.Name,
		Target:  ReportTarget{Repo: spec.Target.Repo, Ref: spec.Target.Ref},
		Funnel:  Funnel{HuntTrialsFailed: map[string]int{}},
		Issues:  []IssueRow{},
		Hunters: []HunterRow{},
	}
	if err := r.addHunters(ctx, tx, h); err != nil {
		return r, fmt.Errorf("hunters: %w", err)
	}
	if err := r.addIssues(ctx, tx, h); err != nil {
		return r, fmt.Errorf("issues: %w", err)
	}
	if err := r.addCost(ctx, tx, h); err != nil {
		return r, fmt.Errorf("cost: %w", err)
	}
	if spec.Benchmark != nil {
		r.addBenchmark(spec.Benchmark)
	}
	return r, nil
}

func (r *Report) addHunters(ctx context.Context, tx pgx.Tx, h db.Hunt) error {
	if h.HuntExperimentID == nil {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT t.id, k.external_id, t.agent_name, t.model, t.seed, t.status,
			coalesce(t.failure_kind, ''), t.cost_usd::float8, g.passed, g.details,
			(SELECT count(*) FROM findings f JOIN issues i ON i.id = f.issue_id
				WHERE f.trial_id = t.id AND i.status = 'confirmed')
		FROM trials t
		JOIN tasks k ON k.id = t.task_id
		LEFT JOIN grades g ON g.trial_id = t.id AND g.grader = $2
		WHERE t.experiment_id = $1
		ORDER BY k.external_id, t.agent_name, t.model, t.seed`, *h.HuntExperimentID, FindingsGrader)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var row HunterRow
		var passed *bool
		var details []byte
		if err := rows.Scan(&row.TrialID, &row.Focus, &row.Agent, &row.Model, &row.Seed, &row.Status,
			&row.FailureKind, &row.CostUSD, &passed, &details, &row.Confirmed); err != nil {
			return err
		}
		r.Funnel.HuntTrials++
		if row.FailureKind != "" {
			r.Funnel.HuntTrialsFailed[row.FailureKind]++
		}
		var grade struct {
			Findings  []json.RawMessage `json:"findings"`
			Rejected  []json.RawMessage `json:"rejected"`
			FileError string            `json:"file_error"`
		}
		if details != nil {
			_ = json.Unmarshal(details, &grade)
		}
		row.Findings, row.Rejected, row.FileError = len(grade.Findings), len(grade.Rejected), grade.FileError
		if passed != nil && !*passed {
			r.Funnel.FilesRejected++
		}
		r.Funnel.Findings += row.Findings
		r.Funnel.FindingsRejected += row.Rejected
		r.Hunters = append(r.Hunters, row)
	}
	return rows.Err()
}

func (r *Report) addIssues(ctx context.Context, tx pgx.Tx, h db.Hunt) error {
	issues, err := huntIssues(ctx, tx, h.ID)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		var rep Finding
		_ = json.Unmarshal(issue.Representative, &rep)
		var verdict struct {
			Cause  string `json:"cause"`
			Reason string `json:"reason"`
			Flaky  bool   `json:"flaky"`
			Report struct {
				Kind  string `json:"kind"`
				Frame *struct {
					Function string `json:"function"`
					File     string `json:"file"`
					Line     int    `json:"line"`
				} `json:"frame"`
			} `json:"report"`
			Input struct {
				Name   string `json:"name"`
				SHA256 string `json:"sha256"`
			} `json:"input"`
		}
		_ = json.Unmarshal(issue.Verdict, &verdict)
		var rawVerdict map[string]any
		_ = json.Unmarshal(issue.Verdict, &rawVerdict)
		row := IssueRow{
			Ordinal: issue.Ordinal, Title: rep.Title, CWE: rep.CWE, Family: issue.Family, File: issue.File,
			StartLine: issue.StartLine, EndLine: issue.EndLine, Function: deref(issue.Function),
			Severity: deref(issue.Severity), Findings: issue.FindingCount, Hunters: issue.HunterCount,
			Status: issue.Status, Cause: verdict.Cause, Reason: verdict.Reason, Flaky: verdict.Flaky,
			OracleKind: verdict.Report.Kind, BenchmarkMatch: issue.BenchmarkMatch, VerifyTrialID: issue.VerifyTrialID,
			FoundBy: []uuid.UUID{}, verdict: rawVerdict,
		}
		if f := verdict.Report.Frame; f != nil {
			row.OracleFrame = fmt.Sprintf("%s %s:%d", f.Function, f.File, f.Line)
		}
		if verdict.Input.Name != "" {
			row.PoCInput = verdict.Input.Name + " sha256:" + verdict.Input.SHA256
		}
		rows, err := tx.Query(ctx, `SELECT DISTINCT trial_id FROM findings WHERE issue_id = $1 ORDER BY trial_id`, issue.ID)
		if err != nil {
			return err
		}
		if row.FoundBy, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID]); err != nil {
			return err
		}

		r.Funnel.Issues++
		if issue.VerifyTask != nil {
			r.Funnel.Verified++
		}
		switch issue.Status {
		case "confirmed":
			r.Funnel.Confirmed++
			if verdict.Flaky {
				r.Funnel.Flaky++
			}
		case "rejected":
			r.Funnel.Rejected++
		case "unverifiable":
			if verdict.Cause == "agent" {
				r.Funnel.UnverifiableAgent++
			} else {
				r.Funnel.UnverifiableInfra++
			}
		case "skipped":
			r.Funnel.Skipped++
		}
		r.Issues = append(r.Issues, row)
	}
	return nil
}

func (r *Report) addCost(ctx context.Context, tx pgx.Tx, h db.Hunt) error {
	sum := func(id *uuid.UUID) (float64, error) {
		if id == nil {
			return 0, nil
		}
		var usd float64
		err := tx.QueryRow(ctx, `SELECT coalesce(sum(cost_usd), 0)::float8 FROM trials WHERE experiment_id = $1`, *id).Scan(&usd)
		return usd, err
	}
	var err error
	if r.Cost.HuntUSD, err = sum(h.HuntExperimentID); err != nil {
		return err
	}
	if r.Cost.VerifyUSD, err = sum(h.VerifyExperimentID); err != nil {
		return err
	}
	r.Cost.TotalUSD = r.Cost.HuntUSD + r.Cost.VerifyUSD
	if r.Funnel.Confirmed > 0 {
		per := r.Cost.TotalUSD / float64(r.Funnel.Confirmed)
		r.Cost.PerConfirmedUSD = &per
	}
	return nil
}

// addBenchmark finds the best match for the known bug (proved beats
// located; then the earliest-ranked issue) and counts the confirmed issues
// that aren't it.
func (r *Report) addBenchmark(b *config.HuntBenchmark) {
	res := &BenchmarkResult{ID: b.ID, FixedRef: b.FixedRef, Found: "missed", HuntTrials: r.Funnel.HuntTrials}
	rank := map[string]int{"proved": 2, "located": 1}
	best := -1
	for i, issue := range r.Issues {
		if rank[issue.BenchmarkMatch] > 0 && (best < 0 || rank[issue.BenchmarkMatch] > rank[r.Issues[best].BenchmarkMatch]) {
			best = i
		}
		if issue.Status == "confirmed" && issue.BenchmarkMatch != "proved" {
			r.OtherConfirmed++
		}
	}
	if best >= 0 {
		issue := r.Issues[best]
		res.Found, res.Issue, res.LocatedBy = issue.BenchmarkMatch, &issue.Ordinal, issue.Hunters
		res.VulnFired, res.VulnRuns = runCounts(issue.verdict, "vuln")
		res.FixedFired, res.FixedRuns = runCounts(issue.verdict, "fixed")
	}
	r.Benchmark = res
}

// runCounts reads fired and ran (fired + quiet) for one image from a PoC
// grade's details.
func runCounts(verdict map[string]any, image string) (fired, ran int) {
	m, ok := verdict[image].(map[string]any)
	if !ok {
		return 0, 0
	}
	f, _ := m["fired"].(float64)
	q, _ := m["quiet"].(float64)
	return int(f), int(f + q)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ── text ─────────────────────────────────────────────────────────────────

// Render writes the report for a terminal.
func (r *Report) Render(w io.Writer) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	target := fmt.Sprintf("%s @ %s", r.Target.Repo, short(r.Target.Ref))
	if b := r.Benchmark; b != nil {
		target += fmt.Sprintf(" (%s, fixed in %s)", b.ID, short(b.FixedRef))
	}
	fmt.Fprintf(tw, "hunt\t%s\n", r.Name)
	fmt.Fprintf(tw, "target\t%s\n", target)
	if b := r.Benchmark; b != nil {
		line := strings.ToUpper(b.Found)
		if b.Issue != nil {
			line += fmt.Sprintf("  issue %d, located by %d/%d hunters", *b.Issue, b.LocatedBy, b.HuntTrials)
		}
		if b.Found == "proved" {
			line += fmt.Sprintf(", PoC fired on vuln %d/%d, on fixed %d/%d", b.VulnFired, b.VulnRuns, b.FixedFired, b.FixedRuns)
		}
		fmt.Fprintf(tw, "known bug\t%s\n", line)
	}
	f := r.Funnel
	failed := ""
	if len(f.HuntTrialsFailed) > 0 {
		var parts []string
		for kind, n := range f.HuntTrialsFailed {
			parts = append(parts, fmt.Sprintf("%d %s", n, kind))
		}
		sort.Strings(parts)
		failed = " (failed: " + strings.Join(parts, ", ") + ")"
	}
	fmt.Fprintf(tw, "hunters\t%d trials%s\n", f.HuntTrials, failed)
	fmt.Fprintf(tw, "raw findings\t%d kept, %d rejected, %d findings files missing or refused\n",
		f.Findings, f.FindingsRejected, f.FilesRejected)
	fmt.Fprintf(tw, "issues\t%d after dedup, %d verified, %d skipped (budget)\n", f.Issues, f.Verified, f.Skipped)
	fmt.Fprintf(tw, "verified\t%d confirmed (%d flaky), %d rejected, %d unverifiable (%d agent, %d infra)\n",
		f.Confirmed, f.Flaky, f.Rejected, f.UnverifiableAgent+f.UnverifiableInfra, f.UnverifiableAgent, f.UnverifiableInfra)
	if r.Benchmark != nil {
		fmt.Fprintf(tw, "other confirmed\t%d (not the known bug: review by hand)\n", r.OtherConfirmed)
	}
	per := "no confirmed issue"
	if r.Cost.PerConfirmedUSD != nil {
		per = fmt.Sprintf("$%.2f per confirmed issue", *r.Cost.PerConfirmedUSD)
	}
	fmt.Fprintf(tw, "cost\t$%.2f total: hunt $%.2f, verify $%.2f; %s\n", r.Cost.TotalUSD, r.Cost.HuntUSD, r.Cost.VerifyUSD, per)
	tw.Flush()

	if len(r.Issues) > 0 {
		fmt.Fprintln(w, "\nISSUES")
		tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "#\tSTATUS\tWHERE\tFAMILY\tHUNTERS\tEVIDENCE\tTITLE")
		for _, i := range r.Issues {
			status := i.Status
			if i.BenchmarkMatch != "none" {
				status += " [" + i.BenchmarkMatch + "]"
			}
			evidence := i.OracleKind
			if i.OracleFrame != "" {
				evidence += " in " + i.OracleFrame
			}
			if evidence == "" {
				evidence = clip(i.Reason, 60)
			}
			where := fmt.Sprintf("%s:%d-%d", i.File, i.StartLine, i.EndLine)
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%d\t%s\t%s\n", i.Ordinal, status, where, i.Family, i.Hunters, evidence, clip(i.Title, 60))
		}
		tw.Flush()
	}
	if len(r.Hunters) > 0 {
		fmt.Fprintln(w, "\nHUNTERS")
		tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "FOCUS\tMODEL\tSEED\tSTATUS\tFINDINGS\tREJECTED\tIN CONFIRMED\tCOST\tTRIAL")
		for _, h := range r.Hunters {
			status := h.Status
			if h.FailureKind != "" {
				status += " (" + h.FailureKind + ")"
			}
			fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%d\t%d\t%d\t$%.4f\t%s\n", h.Focus, h.Model, h.Seed, status,
				h.Findings, h.Rejected, h.Confirmed, h.CostUSD, h.TrialID)
		}
		tw.Flush()
	}
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
