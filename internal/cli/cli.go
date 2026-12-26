package cli

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/ch55secake/nova/internal/config"
	"github.com/spf13/cobra"
)

func jobLimit(cmd *cobra.Command) (*int, error) {
	value, _ := cmd.Flags().GetString("max-jobs")
	if value == "auto" {
		return nil, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 {
		return nil, fmt.Errorf("--max-jobs must be auto or a positive integer")
	}
	return &n, nil
}

func setBuilder(cmd *cobra.Command, b *config.Builder) error {
	if cmd.Flags().Changed("max-jobs") {
		jobs, err := jobLimit(cmd)
		if err != nil {
			return err
		}
		b.MaxJobs = jobs
	}
	if cmd.Flags().Changed("fallback") {
		b.Fallback, _ = cmd.Flags().GetString("fallback")
	}
	return nil
}

const jobHelp = "concurrent builds: auto or a positive integer"

func addBuilderCommand(c *config.Config, path *string) *cobra.Command {
	var host string
	add := &cobra.Command{
		Use: "add NAME", Short: "Register an SSH alias locally", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if _, ok := c.Builders[name]; ok {
				return fmt.Errorf("builder %q already registered", name)
			}
			if host == "" {
				host = name
			}
			if len(c.Builders) == 0 {
				c.Default = name
			}
			jobs, err := jobLimit(cmd)
			if err != nil {
				return err
			}
			fallback, _ := cmd.Flags().GetString("fallback")
			c.Builders[name] = config.Builder{Host: host, MaxJobs: jobs, Fallback: fallback}
			if err := c.Save(*path); err != nil {
				return err
			}
			cmd.Printf("Registered %s (%s)\n", name, host)
			return nil
		},
	}
	add.Flags().StringVar(&host, "host", "", "SSH alias (defaults to NAME)")
	add.Flags().String("max-jobs", "auto", jobHelp)
	add.Flags().String("fallback", "", "alternate builder when busy")
	return add
}

func listBuildersCommand(c *config.Config) *cobra.Command {
	return &cobra.Command{
		Use: "list", Short: "List builders (* marks the default)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if len(c.Builders) == 0 {
				cmd.Println("No builders registered. Run nova builders add NAME.")
				return nil
			}
			d := output(cmd)
			var rows [][]string
			for _, name := range slices.Sorted(maps.Keys(c.Builders)) {
				marker := " "
				if name == c.Default {
					marker = "*"
				}
				b := c.Builders[name]
				if d.width == 0 {
					cmd.Printf("%s %s\t%s\n", marker, name, b.Host)
					continue
				}
				rows = append(rows, []string{marker + " " + name, b.Host, jobSetting(b), cmp.Or(b.Fallback, "—")})
			}
			if len(rows) > 0 {
				return d.table([]string{"  Builder", "SSH host", "Max jobs", "Fallback"}, rows)
			}
			return nil
		},
	}
}

func buildersCommand(c *config.Config, path *string) *cobra.Command {
	builders := &cobra.Command{Use: "builders", Short: "Manage registered builders"}
	existing := func(cmd *cobra.Command, args []string) error {
		name := args[0]
		b, ok := c.Builders[name]
		if !ok {
			return fmt.Errorf("unknown builder %q; run nova builders list", name)
		}
		switch cmd.Name() {
		case "show":
			d := output(cmd)
			d.field("Name", d.heading(name))
			d.field("Host", b.Host)
			if len(b.Routes) > 0 {
				d.field("Alternate routes", b.Routes)
			}
			d.field("Max jobs", jobSetting(b))
			d.field("Default", name == c.Default)
			if b.Fallback != "" {
				d.field("Fallback", b.Fallback)
			}
			return nil
		case "test":
			return probe(cmd, b)
		case "deploy":
			return deploy(cmd, b)
		case "set":
			if err := setBuilder(cmd, &b); err != nil {
				return err
			}
			c.Builders[name] = b
		case "default":
			c.Default = name
		case "remove":
			delete(c.Builders, name)
			if name == c.Default {
				c.Default = ""
			}
		}
		return c.Save(*path)
	}
	set := &cobra.Command{Use: "set NAME", Short: "Change builder settings", Args: cobra.ExactArgs(1), RunE: existing}
	set.Flags().String("max-jobs", "auto", jobHelp)
	set.Flags().String("fallback", "", "alternate builder when busy (empty to disable)")
	set.MarkFlagsOneRequired("max-jobs", "fallback")
	builders.AddCommand(addBuilderCommand(c, path), listBuildersCommand(c), set,
		&cobra.Command{Use: "show NAME", Short: "Show local builder settings", Args: cobra.ExactArgs(1), RunE: existing},
		&cobra.Command{Use: "default NAME", Short: "Select the default builder", Args: cobra.ExactArgs(1), RunE: existing},
		&cobra.Command{Use: "remove NAME", Short: "Remove a local registration", Args: cobra.ExactArgs(1), RunE: existing},
		&cobra.Command{Use: "test NAME", Short: "Check SSH and remote tools", Args: cobra.ExactArgs(1), RunE: existing},
		&cobra.Command{Use: "deploy NAME", Short: "Install or verify the on-demand worker", Args: cobra.ExactArgs(1), RunE: existing},
	)
	return builders
}

func New(version string) *cobra.Command {
	root := &cobra.Command{
		Use:           "nova [flags] [command [args...]]",
		Short:         "Run commands on remote build machines",
		Args:          cobra.ArbitraryArgs,
		Version:       version,
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.SetVersionTemplate("nova {{.Version}}\n")
	root.SetOut(os.Stdout)
	styleHelp(root)
	root.CompletionOptions.DisableDefaultCmd = true
	var path, selected, preferred string
	root.PersistentFlags().StringVar(&path, "config", "", "path to user config.toml")
	root.PersistentFlags().StringVarP(&selected, "builder", "b", "", "builder name (pin commands to this builder)")
	root.Flags().SetInterspersed(false)
	var c config.Config
	var provider string
	var opts runOptions
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		if path == "" {
			dir, err := os.UserConfigDir()
			if err != nil {
				return opts.reject(cmd, err)
			}
			path = filepath.Join(dir, "nova", "config.toml")
		}
		var err error
		c, err = config.Load(path)
		if err != nil {
			return opts.reject(cmd, err)
		}
		return nil
	}

	builders := buildersCommand(&c, &path)
	resolve := func() (string, config.Builder, error) {
		name := cmp.Or(selected, preferred, c.Default)
		if name == "" {
			return "", config.Builder{}, fmt.Errorf("no default builder; register one or specify --builder NAME")
		}
		b, ok := c.Builders[name]
		if !ok {
			return "", config.Builder{}, fmt.Errorf("unknown builder %q; run nova builders list", name)
		}
		if selected != "" {
			b.Fallback = ""
		}
		return name, b, nil
	}
	doctor := &cobra.Command{
		Use: "doctor", Short: "Check the selected builder over SSH", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, b, err := resolve()
			if err != nil {
				return err
			}
			return probe(cmd, b)
		},
	}
	root.RunE = func(cmd *cobra.Command, args []string) error {
		return opts.dispatch(cmd, args, resolve, &c, selected, provider)
	}
	run := &cobra.Command{
		Use:   "run [flags] -- command [args...]",
		Short: "Sync the working tree and run a command on the builder",
		Args:  cobra.ArbitraryArgs,
		RunE:  root.RunE,
	}
	run.Flags().SetInterspersed(false)
	explain := explainCommand(resolve, &c, &opts)
	cross := crossCommand(resolve, &c, &selected, &opts)
	root.AddCommand(cross)
	cross.MarkFlagsMutuallyExclusive("builder", "provision")
	root.AddCommand(graphCommand("graph", resolve, &c), graphCommand("check", resolve, &c))
	root.AddCommand(affectedCommand(resolve, &c))
	root.AddCommand(storageCommand(resolve, false), storageCommand(resolve, true))
	root.AddCommand(shardCommand(resolve, &c), bisectCommand(resolve, &c), providersCommand(&c), routingCommand(), integrateCommand(), explain)
	root.AddCommand(builders, doctor, run, historyCommand(&selected), statsCommand(&selected), sessionsCommand(&selected), benchCommand(resolve, &c))
	for _, cmd := range []*cobra.Command{root, run, explain} {
		cmd.Flags().StringVar(&opts.platform, "platform", "", "required builder OS/architecture")
		cmd.Flags().StringArrayVar(&opts.tools, "requires", nil, "required builder PATH tool (repeatable)")
		cmd.Flags().StringVar(&preferred, "prefer", "", "try this builder first, using its fallback when busy")
		cmd.Flags().StringVar(&provider, "provision", "", "lease a temporary SSH builder from a user-configured provider")
		cmd.Flags().Bool("predictive", false, "allow earlier overflow on sustained demand with enough timing history")
		cmd.MarkFlagsMutuallyExclusive("builder", "prefer", "provision")
		cmd.Flags().BoolVar(&opts.compact, "compact", false, "summarize output and save full streams for nova history logs")
		if cmd != explain {
			cmd.Flags().BoolVar(&opts.profile, "profile", false, "collect tool timings for nova history show ID")
			cmd.Flags().BoolVar(&opts.json, "json", false, "stream newline-delimited JSON build events on stdout")
		}
		cmd.Flags().Bool("sccache", false, "use the builder's sccache for Rust dependencies when available")
		cmd.Flags().Bool("cargo-seed", false, "seed a fresh Cargo target from an idle linked worktree using copy-on-write")
		cmd.Flags().StringVar(&opts.cacheProbe, "artifact-cache", "", "reuse one deterministic file; supply a toolchain fingerprint shell command")
		cmd.Flags().BoolVar(&opts.sharedCache, "shared-cache", false, "request shared result reuse under user policy")
		cmd.MarkFlagsMutuallyExclusive("shared-cache", "artifact-cache")
		cmd.Flags().StringArrayVar(&opts.artifacts, "artifact", nil, "retrieve this project-relative output instead of configured paths (repeatable)")
		cmd.Flags().BoolVar(&opts.noArtifacts, "no-artifacts", false, "skip artifact retrieval")
		cmd.MarkFlagsMutuallyExclusive("artifact", "no-artifacts")
	}
	return root
}

func jobSetting(b config.Builder) string {
	if b.MaxJobs == nil {
		return "auto"
	}
	return strconv.Itoa(*b.MaxJobs)
}
