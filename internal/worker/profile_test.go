package worker

import (
	"context"
	"encoding/json"
	"io"
	"testing"
)

func TestProcessUsage(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var result Event
	err := execute(ctx, cancel, func(e Event) error { result = e; return nil }, t.TempDir(), Request{
		Argv: []string{"sh", "-c", "sh -c 'sleep 0.01'; exit 23"},
	})
	u := result.Usage
	if err != nil || result.Code != 23 || u == nil || u.Wall <= 0 || u.CPU < 0 || u.Setup+u.Wall != result.Execution || u.MaxRSS <= 0 {
		t.Fatalf("exit %d, usage %+v, execution %s: %v", result.Code, u, result.Execution, err)
	}
}

func BenchmarkProfile(b *testing.B) {
	for _, mode := range []string{"off", "empty", "span"} {
		b.Run(mode, func(b *testing.B) {
			root := b.TempDir()
			ctx, cancel := context.WithCancel(b.Context())
			defer cancel()
			enc := json.NewEncoder(io.Discard)
			write := func(e Event) error { return enc.Encode(e) }
			req := Request{Argv: []string{"sh", "-c", `if [ "$1" = span ]; then printf '%s' '[{"id":1,"stage":"build","duration_ns":100,"after":[]}]' > "$NOVA_PROFILE"; fi`, "_", mode}}
			req.Profile = mode != "off"
			for b.Loop() {
				if err := execute(ctx, cancel, write, root, req); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
