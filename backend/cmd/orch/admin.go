package main

// Operator commands for tenant secrets and limits.

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"
	"github.com/spf13/cobra"

	"github.com/aadarshkt/agent-orch/backend/internal/db"
	"github.com/aadarshkt/agent-orch/backend/internal/tenancy"
)

var secretNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,199}$`)

func setSecretCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set-secret <tenant-slug> <NAME>",
		Short: "Store a tenant secret, encrypted (the value is read from stdin)",
		Long: "Store a tenant secret encrypted with SECRETS_MASTER_KEY. The value is read from\n" +
			"stdin, never from the command line (which other users of the host can see):\n\n" +
			"  orch admin set-secret acme OPENROUTER_API_KEY < key.txt\n\n" +
			"Provider keys the gateway uses: ANTHROPIC_API_KEY, OPENAI_API_KEY,\n" +
			"OPENROUTER_API_KEY, OPENCODE_API_KEY (optional: free OpenCode Zen models need\n" +
			"none) and COMMAND_CODE_API_KEY. Runtimes name any other secrets they need in\n" +
			"`secrets:`.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			slug, name := args[0], args[1]
			if !secretNameRE.MatchString(name) {
				return fmt.Errorf("secret name %q: use letters, digits and _ (an environment variable name)", name)
			}
			box, err := tenancy.SecretBoxFromEnv()
			if err != nil {
				return err
			}
			if info, err := os.Stdin.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
				fmt.Fprintln(cmd.ErrOrStderr(), "paste the value and press Enter (it will show on screen; prefer `< file`):")
			}
			value, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			value = strings.TrimRight(value, "\r\n")
			if value == "" {
				return errors.New("empty value: nothing stored")
			}
			ctx := cmd.Context()
			pool, err := db.Open(ctx, db.URL())
			if err != nil {
				return err
			}
			defer pool.Close()
			tenantID, err := tenantBySlug(cmd, pool.QueryRow(ctx, `SELECT id FROM tenants WHERE slug = $1`, slug), slug)
			if err != nil {
				return err
			}
			if err := tenancy.PutSecret(ctx, pool, box, tenantID, name, value); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "stored %s for tenant %q\n", name, slug)
			return nil
		},
	}
}

func setLimitsCmd() *cobra.Command {
	var budget string
	var maxConcurrent int
	cmd := &cobra.Command{
		Use:   "set-limits <tenant-slug>",
		Short: "Set a tenant's monthly budget and concurrent-trial cap",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if budget == "" && maxConcurrent == 0 {
				return errors.New("nothing to set: pass --monthly-budget and/or --max-concurrent")
			}
			ctx := cmd.Context()
			pool, err := db.Open(ctx, db.URL())
			if err != nil {
				return err
			}
			defer pool.Close()
			tenantID, err := tenantBySlug(cmd, pool.QueryRow(ctx, `SELECT id FROM tenants WHERE slug = $1`, args[0]), args[0])
			if err != nil {
				return err
			}
			if budget != "" {
				var value *decimal.Decimal
				if budget != "none" {
					d, err := decimal.NewFromString(budget)
					if err != nil || d.IsNegative() {
						return fmt.Errorf("--monthly-budget %q: a USD amount, or none", budget)
					}
					value = &d
				}
				if _, err := pool.Exec(ctx, `UPDATE tenants SET monthly_budget_usd = $2 WHERE id = $1`, tenantID, value); err != nil {
					return err
				}
			}
			if maxConcurrent < 0 {
				return errors.New("--max-concurrent must be positive")
			}
			if maxConcurrent > 0 {
				if _, err := pool.Exec(ctx, `UPDATE tenants SET max_concurrent_trials = $2 WHERE id = $1`, tenantID, maxConcurrent); err != nil {
					return err
				}
			}
			fmt.Fprintf(cmd.OutOrStdout(), "updated tenant %q\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&budget, "monthly-budget", "", "monthly budget in USD, or none")
	cmd.Flags().IntVar(&maxConcurrent, "max-concurrent", 0, "most trials running at once")
	return cmd
}

func tenantBySlug(_ *cobra.Command, row pgx.Row, slug string) (uuid.UUID, error) {
	var id uuid.UUID
	err := row.Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, fmt.Errorf("no tenant %q", slug)
	}
	return id, err
}
