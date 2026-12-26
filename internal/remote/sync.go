package remote

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/worker"
	"github.com/ch55secake/nova/internal/workspace"
)

func (s SSH) transferCommand(escapedQuote string) string {
	args := s.sshArgs()
	if s.SSHConfig != "" {
		args[len(args)-1] = "'" + strings.ReplaceAll(s.SSHConfig, "'", escapedQuote) + "'"
	}
	return "ssh " + strings.Join(args, " ")
}

func (s SSH) rsyncSSH() string { return s.transferCommand("''") }

func (s SSH) ClearGraph(ctx context.Context, graph workspace.GraphSnapshot) error {
	if len(s.Routes) > 0 {
		if _, err := s.Detect(ctx); err != nil {
			return err
		}
	}
	return s.Command(ctx, `rm -rf "$HOME/`+graph.Stage()+`"`).Run()
}

func (s *session) sync(ctx context.Context, run *build.Run) error {
	req := &s.req
	files := req.Source.Files
	if g := req.Source.Graph; g != nil && (g.Count < 0 || g.Count > len(files) || req.Source.Snapshot == "") {
		return fmt.Errorf("invalid frozen inventory for %s", s.Host)
	}
	compare := s.hint.Generation != "" && !req.Source.Disposable && len(files) > 0 && len(files) <= workspace.MaxCompareFiles
	inventory := worker.Prepare{Files: files, Index: req.Source.Index, Compare: compare}
	if g := req.Source.Graph; g != nil {
		inventory.Give, inventory.Take = g.Give, g.Take
	}
	if err := s.enc.Encode(inventory); err != nil {
		return fmt.Errorf("send file inventory to %s: %w", s.Host, err)
	}
	var ready worker.Ready
	if err := s.dec.Decode(&ready); err != nil {
		return fmt.Errorf("reserve workspace on %s: %w", s.Host, err)
	}
	if ready.GraphHit && req.Source.Graph == nil {
		return fmt.Errorf("unexpected graph snapshot from %s", s.Host)
	}
	if ready.Replica < 0 || ready.Replica >= ready.MaxJobs || (req.MaxJobs != 0 && ready.MaxJobs != req.MaxJobs) {
		return fmt.Errorf("invalid workspace reservation from %s: replica %d, limit %d", s.Host, ready.Replica, ready.MaxJobs)
	}
	req.Source = req.Source.Replica(ready.Replica)
	run.MaxJobs = ready.MaxJobs
	run.Workspace, run.RemoteRoot = req.Source.ID, ready.Root
	if req.TrackWorkspace && ready.Generation != "" && s.hint.Tools != "" {
		run.ColdWorkspace = s.hint.Generation == ""
		run.Hint = build.WorkspaceHint{Tools: s.hint.Tools, Generation: ready.Generation}
	}
	run.Queue = max(run.Queue, ready.Queue)
	if err := run.Enter(build.Syncing); err != nil {
		return err
	}
	if compare {
		// The live checkout may have changed since test selection. Compare
		// the same frozen bytes that upload will read.
		local := workspace.SourceChecksums(ctx, cmp.Or(req.Source.Snapshot, run.Root), files)
		var sums []byte
		if err := s.dec.Decode(&sums); err != nil {
			return fmt.Errorf("read source checksums from %s: %w", s.Host, err)
		}
		files = workspace.ChangedSources(files, local, sums)
	}
	path := req.Source.Path()
	if graph := req.Source.Graph; graph != nil {
		if err := s.upload(ctx, run, files[graph.Count:], path); err != nil {
			return err
		}
		files, path = files[:graph.Count], graph.Path()
		if ready.GraphHit {
			files = nil
		}
	}
	dest := s.Host + ":" + path + "/"
	if ready.NeedGit {
		// Use a private ref on the builder, never a configured Git remote.
		// Git negotiates missing objects, including unpublished local commits.
		git := exec.CommandContext(ctx, "git", "push", "--quiet", "--no-verify", "--no-signed",
			"--no-follow-tags", "--recurse-submodules=no", dest+".git", "+"+req.Source.Head+":refs/nova/source")
		git.Dir = run.Root
		// Git uses the shell, whereas rsync's -e parser doubles literal quotes.
		git.Env = append(os.Environ(), "GIT_SSH_COMMAND="+s.transferCommand(`'\''`))
		git.Stderr = s.Stderr
		if err := git.Run(); err != nil {
			return fmt.Errorf("transfer Git objects to %s: %w", s.Host, err)
		}
	}
	if len(req.Source.Blobs) > 0 && !ready.GraphHit {
		if err := s.sendBlobs(ctx, run.Root, path); err != nil {
			return err
		}
	}
	if err := s.upload(ctx, run, files, path); err != nil {
		return err
	}
	if err := s.enc.Encode(worker.Start{Synced: true}); err != nil {
		return fmt.Errorf("start command on %s: %w", s.Host, err)
	}
	return nil
}

func (s *session) upload(ctx context.Context, run *build.Run, files []string, path string) error {
	req := &s.req
	dest := s.Host + ":" + path + "/"
	// macOS openrsync follows symlinks when reading --files-from and fails
	// on dangling targets. Pass relative paths directly in bounded batches.
	// -c catches same-size edits within one timestamp tick.
	for len(files) > 0 {
		args := []string{"-lptcR", "--stats", "-e", s.rsyncSSH()}
		// Only private snapshots can contain verified directory outputs.
		// Never recurse into a live checkout and bypass its exclusions.
		if req.Source.Snapshot != "" {
			args = append(args, "-r")
		}
		for size := 0; len(files) > 0 && size < 128*1024; {
			args = append(args, "./"+files[0])
			size += len(files[0]) + 16
			files = files[1:]
		}
		rsync := exec.CommandContext(ctx, "rsync", append(args, dest)...)
		rsync.Dir = cmp.Or(req.Source.Snapshot, run.Root)
		rsync.Stderr = s.Stderr
		if err := transfer(rsync, &run.Upload); err != nil {
			return fmt.Errorf("sync files to %s: %w", s.Host, err)
		}
	}
	return nil
}

// Stream staged blobs directly to the reserved replica. They need not match
// the working files, and may be too large to buffer in the JSON protocol.
func (s *session) sendBlobs(ctx context.Context, root, path string) error {
	src := s.req.Source
	pack := exec.CommandContext(ctx, "git", "pack-objects", "--stdout", "--quiet")
	pack.Dir = root
	pack.Stdin = strings.NewReader(strings.Join(src.Blobs, "\n") + "\n")
	pack.Stderr = s.Stderr
	pipe, err := pack.StdoutPipe()
	if err != nil {
		return err
	}
	if err := pack.Start(); err != nil {
		return fmt.Errorf("pack staged Git objects: %w", err)
	}
	unpack := s.Command(ctx, "git -C "+path+" unpack-objects -q")
	unpack.Stdin = pipe
	err = unpack.Run()
	_ = pipe.Close()
	packErr := pack.Wait()
	if err != nil {
		return fmt.Errorf("transfer staged Git objects to %s: %w", s.Host, err)
	}
	if packErr != nil {
		return fmt.Errorf("pack staged Git objects: %w", packErr)
	}
	return nil
}

// Both rsync and macOS openrsync report literal (unmatched) file data.
// Count payload bytes, excluding protocol traffic and reused blocks.
func transfer(cmd *exec.Cmd, total *build.Transfer) error {
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	stats, err := cmd.Output()
	for line := range strings.Lines(string(stats)) {
		label, value, ok := strings.Cut(line, ": ")
		if !ok {
			continue
		}
		number, _, _ := strings.Cut(strings.TrimSpace(value), " ")
		n, err := strconv.ParseInt(strings.ReplaceAll(number, ",", ""), 10, 64)
		if err != nil {
			continue
		}
		switch label {
		case "Number of files transferred", "Number of regular files transferred":
			total.Files += n
		case "Literal data", "Unmatched data":
			total.Bytes += n
		}
	}
	return err
}
