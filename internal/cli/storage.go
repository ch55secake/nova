package cli

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/ch55secake/nova/internal/remote"
	"github.com/ch55secake/nova/internal/worker"
	"github.com/spf13/cobra"
)

func storageCommand(resolve resolver, gc bool) *cobra.Command {
	var req worker.StorageRequest
	cmd := &cobra.Command{Use: "storage", Short: "Inspect builder workspace usage and free space", Args: cobra.NoArgs}
	if gc {
		cmd.Use = "gc"
		cmd.Short = "Preview or apply oldest-first workspace cleanup on one builder"
		cmd.Flags().BoolVar(&req.Apply, "apply", false, "delete the selected idle workspaces")
		cmd.Flags().BoolVar(&req.All, "all", false, "select all idle workspaces instead of applying policy limits")
	}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		name, b, err := resolve()
		if err != nil {
			return err
		}
		req.Limits = b.Storage
		if gc && !req.All && b.Storage.MaxGiB == 0 && b.Storage.FreeGiB == 0 {
			return fmt.Errorf("no storage limits for %s; configure [storage.%s] in policy.toml or use --all", name, name)
		}
		client := remote.SSH{Host: b.Host, Routes: b.Routes, Stderr: cmd.ErrOrStderr()}
		deployment, err := client.Deploy(cmd.Context())
		if err != nil {
			return err
		}
		check := client.Command(cmd.Context(), `exec "$HOME/.nova/workers/`+deployment.Digest+`/nova-worker" storage`)
		data, err := json.Marshal(req)
		if err != nil {
			return err
		}
		check.Stdin = bytes.NewReader(data)
		out, err := check.Output()
		if err != nil {
			return fmt.Errorf("inspect storage on %s: %w", name, err)
		}
		var report worker.StorageReport
		if err := json.Unmarshal(out, &report); err != nil {
			return err
		}
		d := output(cmd)
		d.field("Builder", name)
		d.field("Free", space(report.Free))
		d.field("Workspaces", space(report.Used))
		if b.Storage.MaxGiB > 0 {
			d.field("Workspace budget", space(b.Storage.MaxGiB<<30))
		}
		if b.Storage.FreeGiB > 0 {
			d.field("Minimum free", space(b.Storage.FreeGiB<<30))
		}
		var rows [][]string
		var selected int64
		for _, item := range report.Entries {
			if len(item.ID) < 64 {
				return fmt.Errorf("invalid workspace ID from %s", name)
			}
			status := "idle"
			switch {
			case item.Busy:
				status = "busy"
			case gc && item.Evict:
				selected += item.Used
				status = "would remove"
				if req.Apply {
					status = "removed"
				}
			}
			if gc && !item.Evict {
				continue
			}
			rows = append(rows, []string{item.ID[:12] + item.ID[64:], space(item.Used), item.Last.Local().Format("2006-01-02 15:04"), status})
		}
		if gc {
			label := "Dry run (use --apply)"
			if req.Apply {
				label = "Removed"
			}
			d.field(label, fmt.Sprintf("%d workspaces, %s", len(rows), space(selected)))
		}
		if len(rows) == 0 {
			return nil
		}
		return d.table([]string{"Workspace", "Size", "Last sync", "Status"}, rows)
	}
	return cmd
}

func space(n int64) string {
	return fmt.Sprintf("%.2f GiB", float64(n)/(1<<30))
}
