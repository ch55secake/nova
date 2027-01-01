package cli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/history"
	"github.com/ch55secake/nova/internal/workspace"
	"github.com/spf13/cobra"
)

type checkChoice struct {
	serial  bool
	started time.Time
	key     string
}

func chooseSerial(serial, parallel time.Duration, ns, np int) bool {
	if min(ns, np) < 3 {
		return ns <= np
	}
	return parallel+max(100*time.Millisecond, serial/20) >= serial
}

func planCheck(cmd *cobra.Command, p *workspace.Project, g *graphPlan, resolve resolver, c *config.Config, strategy string, profile bool) (checkChoice, error) {
	pick := checkChoice{started: time.Now()}
	if strategy != "auto" && strategy != "serial" && strategy != "parallel" {
		return pick, fmt.Errorf("choose --strategy auto, serial or parallel")
	}
	if len(g.Serial) == 0 {
		if strategy == "serial" {
			return pick, fmt.Errorf("set serial in the check plan first")
		}
		return pick, nil
	}
	if p.Source.Dir != "." {
		return pick, fmt.Errorf("run adaptive checks at the project root")
	}
	name, b, err := resolve()
	if err != nil {
		return pick, err
	}
	balance, _ := cmd.Flags().GetBool("balance")
	key, err := json.Marshal([]any{p.Root, p.Requirements, p.Cache, g, name, b, c.Builders[b.Fallback], balance, profile})
	if err != nil {
		return pick, err
	}
	pick.key = fmt.Sprintf("%x", sha256.Sum256(key))
	pick.serial = strategy != "parallel"
	if strategy == "auto" {
		store, err := history.Open()
		if err == nil {
			defer func() { _ = store.Close() }()
			s, ns, e1 := store.CheckTiming(cmd.Context(), pick.key, true)
			p, np, e2 := store.CheckTiming(cmd.Context(), pick.key, false)
			cooling, e3 := store.CheckCoolingDown(cmd.Context(), pick.key)
			if e1 == nil && e2 == nil && e3 == nil {
				pick.serial = cooling || chooseSerial(s, p, ns, np)
				if show, _ := cmd.Flags().GetBool("timings"); show {
					diag := displayFor(cmd.ErrOrStderr())
					diag.message("check history: serial %s (n=%d), parallel %s (n=%d)", duration(s), ns, duration(p), np)
					if cooling {
						diag.message("using serial checks after a recent parallel failure")
					}
				}
			}
		}
	}
	return pick, nil
}

func (p checkChoice) finish(cmd *cobra.Command, err error) {
	elapsed := time.Since(p.started)
	if show, _ := cmd.Flags().GetBool("timings"); show {
		mode := "parallel"
		if p.serial {
			mode = "serial"
		}
		displayFor(cmd.ErrOrStderr()).message("%s check took %s", mode, duration(elapsed))
	}
	if cmd.Context().Err() != nil || p.key == "" {
		return
	}
	if store, openErr := history.Open(); openErr == nil {
		defer func() { _ = store.Close() }()
		if err == nil {
			_ = store.RecordCheck(p.key, p.serial, elapsed)
		} else if !p.serial {
			_ = store.RecordGraphFailure(p.key)
		}
	}
}
