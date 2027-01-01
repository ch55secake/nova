package cli

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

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

const jobHelp = "concurrent build `LIMIT` (auto or a positive integer)"

func oneArg(cmd *cobra.Command, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("expected one argument; usage: %s", cmd.UseLine())
	}
	return nil
}

func commandArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("expected a command; usage: %s", cmd.UseLine())
	}
	return nil
}

// Cobra otherwise prints the group help and exits successfully for a typo.
func commandGroup(name, short string) *cobra.Command {
	return &cobra.Command{
		Use: name, Short: short, Args: subcommandArgs, SuggestionsMinimumDistance: 1,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
}

func subcommandArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	hint := cmd.CommandPath() + " --help"
	if matches := cmd.SuggestionsFor(args[0]); len(matches) == 1 {
		hint = cmd.CommandPath() + " " + matches[0] + " --help"
	}
	return fmt.Errorf("unknown command %q for %s; run %s", args[0], cmd.CommandPath(), hint)
}

func addBuilderCommand(c *config.Config, path *string) *cobra.Command {
	var host string
	add := &cobra.Command{
		Use: "add NAME", Short: "Register an SSH alias locally", Args: oneArg,
		Example: "  nova builders add mac-builder\n  nova builders add linux --host build-box --fallback mac-builder",
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if _, ok := c.Builders[name]; ok {
				return fmt.Errorf("builder %q already registered; run nova builders show %s", name, name)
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
			message := "Registered " + name
			if name != host {
				message += " (SSH host: " + host + ")"
			}
			if name == c.Default {
				message += " as the default builder"
			}
			return output(cmd).line(message)
		},
	}
	add.Flags().StringVar(&host, "host", "", "SSH `ALIAS` (defaults to NAME)")
	add.Flags().String("max-jobs", "auto", jobHelp)
	add.Flags().String("fallback", "", "try builder `NAME` when busy")
	return add
}

func listBuildersCommand(c *config.Config) *cobra.Command {
	return &cobra.Command{
		Use: "list", Short: "List builders (* marks the default)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d := output(cmd)
			if len(c.Builders) == 0 {
				return d.line("No builders registered. Run nova builders add NAME.")
			}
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
				return d.table([]string{"  Builder", "SSH host", "Max jobs", "Fallback"}, rows, "Max jobs", "Fallback")
			}
			return nil
		},
	}
}

func buildersCommand(c *config.Config, path *string) *cobra.Command {
	builders := commandGroup("builders", "Manage registered builders")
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
				d.field("Alternate routes", strings.Join(b.Routes, ", "))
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
		if err := c.Save(*path); err != nil {
			return err
		}
		if d := output(cmd); d.width > 0 {
			switch cmd.Name() {
			case "set":
				d.field("Updated builder", name)
				d.field("Max jobs", jobSetting(b))
				d.field("Fallback", cmp.Or(b.Fallback, "none"))
			case "default":
				d.field("Default builder", name)
			case "remove":
				d.field("Removed builder", name)
				if c.Default == "" && len(c.Builders) > 0 {
					return d.line("Choose a default with nova builders default NAME.")
				}
			}
		}
		return nil
	}
	set := &cobra.Command{Use: "set NAME", Short: "Change builder settings", Args: oneArg, RunE: existing}
	set.Flags().String("max-jobs", "auto", jobHelp)
	set.Flags().String("fallback", "", "try builder `NAME` when busy (empty to disable)")
	set.MarkFlagsOneRequired("max-jobs", "fallback")
	builders.AddCommand(addBuilderCommand(c, path), listBuildersCommand(c), set,
		&cobra.Command{Use: "show NAME", Short: "Show local builder settings", Args: oneArg, RunE: existing},
		&cobra.Command{Use: "default NAME", Short: "Select the default builder", Args: oneArg, RunE: existing},
		&cobra.Command{Use: "remove NAME", Short: "Remove a local registration", Args: oneArg, RunE: existing},
		&cobra.Command{Use: "test NAME", Short: "Check SSH and remote tools", Args: oneArg, RunE: existing},
		&cobra.Command{Use: "deploy NAME", Short: "Install or verify the on-demand worker", Args: oneArg, RunE: existing},
	)
	return builders
}

func New(version string) *cobra.Command {
	root := &cobra.Command{
		Use:           "nova [flags] program [args...]",
		Short:         "Run commands on remote builders",
		Long:          "Nova runs programs on remote builders over SSH. Put Nova flags first.\nNames outside the command list run on the builder. Use nova run -- PROGRAM for a name shared with a Nova command.",
		Example:       "  nova status\n  nova make build\n  nova --compact cargo test\n  nova run -- go test ./...",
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
	root.PersistentFlags().StringVar(&path, "config", "", "read user settings from `FILE`")
	root.PersistentFlags().StringVarP(&selected, "builder", "b", "", "select builder `NAME`")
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
			if len(c.Builders) == 0 {
				return "", config.Builder{}, fmt.Errorf("no builders registered; run nova builders add NAME")
			}
			return "", config.Builder{}, fmt.Errorf("no default builder; run nova builders default NAME or pass --builder NAME")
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
		Use: "doctor", Short: "Check SSH and tools on the selected builder", Args: cobra.NoArgs,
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
		Use:     "run [flags] -- command [args...]",
		Short:   "Sync the working tree and run a command on the builder",
		Example: "  nova run -- make check\n  nova run --artifact dist -- npm run build",
		Args:    cobra.ArbitraryArgs,
		RunE:    root.RunE,
	}
	run.Flags().SetInterspersed(false)
	explain := explainCommand(resolve, &c, &opts)
	cross := crossCommand(resolve, &c, &selected, &opts)
	group := func(id, title string, commands ...*cobra.Command) {
		root.AddGroup(&cobra.Group{ID: id, Title: title + ":"})
		for _, cmd := range commands {
			cmd.GroupID = id
		}
		root.AddCommand(commands...)
	}
	group("inspect", "Status and history", statusCommand(&c, &selected), doctor, historyCommand(&selected), sessionsCommand(&selected), statsCommand(&selected))
	group("run", "Build and test", run, affectedCommand(resolve, &c), benchCommand(resolve, &c), bisectCommand(resolve, &c),
		graphCommand("check", resolve, &c), cross, graphCommand("graph", resolve, &c), shardCommand(resolve, &c))
	group("manage", "Builders and storage", builders, providersCommand(&c), storageCommand(resolve, false), storageCommand(resolve, true))
	group("routing", "Routing and integration", explain, routingCommand(), integrateCommand())
	cross.MarkFlagsMutuallyExclusive("builder", "provision")
	root.SetHelpCommandGroupID("inspect")
	for _, cmd := range []*cobra.Command{root, run, explain} {
		cmd.Flags().StringVar(&opts.platform, "platform", "", "require `OS/ARCH`, e.g. linux/amd64")
		cmd.Flags().StringArrayVar(&opts.tools, "requires", nil, "require `TOOL` on the builder's PATH (repeatable)")
		cmd.Flags().StringVar(&preferred, "prefer", "", "try builder `NAME` first, then its fallback")
		cmd.Flags().StringVar(&provider, "provision", "", "lease a temporary builder from `PROVIDER`")
		cmd.Flags().Bool("predictive", false, "use timing history to start overflow builders earlier")
		cmd.MarkFlagsMutuallyExclusive("builder", "prefer", "provision")
		cmd.Flags().BoolVar(&opts.compact, "compact", false, "summarize output and save full streams for nova history logs")
		if cmd != explain {
			cmd.Flags().BoolVar(&opts.profile, "profile", false, "collect tool timings for nova history show ID")
			cmd.Flags().BoolVar(&opts.json, "json", false, "stream newline-delimited JSON build events on stdout")
		}
		rustFlags(cmd)
		cmd.Flags().StringVar(&opts.cacheProbe, "artifact-cache", "", "cache one file using `COMMAND` to identify the toolchain")
		cmd.Flags().BoolVar(&opts.sharedCache, "shared-cache", false, "request shared result reuse under user policy")
		cmd.MarkFlagsMutuallyExclusive("shared-cache", "artifact-cache")
		cmd.Flags().StringArrayVar(&opts.artifacts, "artifact", nil, "retrieve project-relative `PATH` instead of configured outputs (repeatable)")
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
