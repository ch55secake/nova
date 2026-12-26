package worker

import (
	"context"
	"encoding/json"
	"io"
	"testing"
)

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
