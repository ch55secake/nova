package cli

import (
	"fmt"
	"time"

	"github.com/ch55secake/nova/internal/history"
	"github.com/ch55secake/nova/internal/resonance"
	"github.com/spf13/cobra"
)

func exportHistoryCommand() *cobra.Command {
	var filter history.Filter
	var alias string
	var watch, builders bool
	cmd := &cobra.Command{
		Use: "export", Short: "Send selected build timings to Resonance", Args: subcommandArgs,
		Example: "  nova history export --project app --as my-app\n  nova history export enable --as my-app",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if filter.Project == "" || !resonance.ValidAlias(alias) || filter.Limit < 1 || filter.Limit > 32 {
				return fmt.Errorf("specify --project NAME, --as ALIAS (1–64 lowercase letters, digits, _ or -, starting with a letter or digit) and --limit 1–32")
			}
			sent := map[int64]bool{}
			for {
				runs, err := recentBuilds(filter)
				if err != nil {
					return err
				}
				pending := runs[:0]
				next := map[int64]bool{}
				for _, r := range runs {
					if sent[r.ID] {
						next[r.ID] = true
					} else if resonance.Completed(r) {
						pending = append(pending, r)
					}
				}
				n, err := resonance.Send(cmd.Context(), pending, alias, builders)
				if err != nil {
					if !watch || err == resonance.ErrCredential {
						return err
					}
					cmd.PrintErrf("nova: %v; retrying in 30s\n", err)
				} else {
					for _, r := range pending {
						next[r.ID] = true
					}
					if n > 0 || !watch {
						cmd.Printf("Sent %s to Resonance.\n", count(int64(n), "span"))
					}
				}
				sent = next
				if !watch {
					return nil
				}
				select {
				case <-cmd.Context().Done():
					return nil
				case <-time.After(30 * time.Second):
				}
			}
		},
	}
	sinceFlag(cmd, &filter)
	cmd.AddCommand(exportControls()...)
	cmd.Flags().StringVar(&filter.Project, "project", "", "local project directory `NAME` (required)")
	cmd.Flags().StringVar(&alias, "as", "", "registered Resonance project `ALIAS` (required)")
	cmd.Flags().IntVarP(&filter.Limit, "limit", "n", 20, "consider the last `N` entries (1–32)")
	cmd.Flags().BoolVar(&builders, "include-builders", false, "include builder names that are registered aliases")
	cmd.Flags().BoolVar(&watch, "watch", false, "continue checking recent history every 30 seconds")
	return cmd
}
