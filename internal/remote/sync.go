package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"

	"github.com/ch55secake/nova/internal/worker"
)

const transferSSH = "ssh -T -o BatchMode=yes -o ConnectTimeout=5"

func (s SSH) sync(ctx context.Context, root string, req worker.Request, enc *json.Encoder, dec *json.Decoder) error {
	if err := enc.Encode(req); err != nil {
		return fmt.Errorf("send request to %s: %w", s.Host, err)
	}
	var ready worker.Ready
	if err := dec.Decode(&ready); err != nil {
		return fmt.Errorf("reserve workspace on %s: %w", s.Host, err)
	}
	dest := s.Host + ":" + req.Source.Path() + "/"
	if ready.NeedGit {
		// Use a private ref on the builder, never a configured Git remote.
		// Git negotiates missing objects, including unpublished local commits.
		git := exec.CommandContext(ctx, "git", "push", "--quiet", "--no-verify", "--no-signed",
			"--no-follow-tags", "--recurse-submodules=no", dest+".git", "+"+req.Source.Head+":refs/nova/source")
		git.Dir = root
		git.Env = append(os.Environ(), "GIT_SSH_COMMAND="+transferSSH)
		git.Stderr = s.Stderr
		if err := git.Run(); err != nil {
			return fmt.Errorf("transfer Git objects to %s: %w", s.Host, err)
		}
	}
	// macOS openrsync follows symlinks when reading --files-from and fails
	// on dangling targets. Pass relative paths directly in bounded batches.
	// -c catches same-size edits within one timestamp tick.
	for files := req.Source.Files; len(files) > 0; {
		args := []string{"-lptcR", "-e", transferSSH}
		for size := 0; len(files) > 0 && size < 128*1024; {
			args = append(args, "./"+files[0])
			size += len(files[0]) + 16
			files = files[1:]
		}
		rsync := exec.CommandContext(ctx, "rsync", append(args, dest)...)
		rsync.Dir = root
		rsync.Stderr = s.Stderr
		if err := rsync.Run(); err != nil {
			return fmt.Errorf("sync files to %s: %w", s.Host, err)
		}
	}
	if err := enc.Encode(worker.Start{Synced: true}); err != nil {
		return fmt.Errorf("start command on %s: %w", s.Host, err)
	}
	return nil
}
