// Package resonance exports only allowlisted phase data from completed history.
package resonance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/ch55secake/nova/internal/build"
	common "go.opentelemetry.io/proto/otlp/common/v1"
	resource "go.opentelemetry.io/proto/otlp/resource/v1"
	trace "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

const endpoint = "https://ingest.caelurium.dev/v1/traces"

var aliasPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
var revisionPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
var taskPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func ValidAlias(s string) bool { return aliasPattern.MatchString(s) }

func Completed(r build.Run) bool {
	switch r.Status {
	case "succeeded", "failed", "cancelled", "interrupted":
		return true
	}
	return false
}

func text(key, value string) *common.KeyValue {
	return &common.KeyValue{Key: key, Value: &common.AnyValue{Value: &common.AnyValue_StringValue{StringValue: value}}}
}

func number(key string, value int64) *common.KeyValue {
	return &common.KeyValue{Key: key, Value: &common.AnyValue{Value: &common.AnyValue_IntValue{IntValue: value}}}
}

func category(argv []string) string {
	if len(argv) >= 2 {
		switch argv[0] {
		case "cargo", "go", "make", "npm", "uv":
			switch argv[1] {
			case "build", "test", "check", "lint":
				return argv[1]
			case "bench", "benchmark":
				return "benchmark"
			case "clippy", "vet":
				return "lint"
			case "pytest":
				return "test"
			}
		}
	}
	return "other"
}

func spans(r build.Run, project string, builders bool) []*trace.Span {
	if !Completed(r) || r.Started.UnixNano() <= 0 || !ValidAlias(project) {
		return nil
	}
	// Stable on replay. Never derive correlation IDs from command or session text.
	key := sha256.Sum256([]byte(fmt.Sprintf("nova:%s:%d:%d", project, r.ID, r.Started.UnixNano())))
	outcome := "failure"
	switch r.Status {
	case "succeeded":
		outcome = "success"
	case "cancelled", "interrupted":
		outcome = "cancelled"
	}
	task := hex.EncodeToString(key[16:])
	if taskPattern.MatchString(r.ExportTask) {
		task = r.ExportTask
	}
	attrs := []*common.KeyValue{
		text("resonance.project", project),
		text("resonance.task", task),
		text("resonance.build", hex.EncodeToString(key[:16])),
		number("resonance.attempt", 1),
		text("resonance.outcome", outcome),
		text("resonance.category", category(r.Argv)),
	}
	if !r.Dirty && revisionPattern.MatchString(r.Head) {
		attrs = append(attrs, text("resonance.commit", r.Head))
	}
	if builders && ValidAlias(r.Builder) {
		attrs = append(attrs, text("resonance.builder", r.Builder))
	}
	// History stores phase durations, not phase boundaries. Reconstruct
	// contiguous spans at the build start, omitting unobserved phases.
	start := r.Started
	var result []*trace.Span
	for i, d := range []time.Duration{r.Queue, r.Sync, r.Execution, r.Retrieval} {
		if d <= 0 {
			continue
		}
		end := start.Add(d)
		id := sha256.Sum256(append(key[:], byte(i)))
		result = append(result, &trace.Span{
			TraceId: key[:16], SpanId: id[:8], Name: []string{"queue", "sync", "execute", "retrieve"}[i],
			StartTimeUnixNano: uint64(start.UnixNano()), EndTimeUnixNano: uint64(end.UnixNano()), Attributes: attrs,
		})
		start = end
	}
	return result
}

// Build measurements belong to the first observed phase only. History uses
// zero for unrecorded counters, so check durations before truncating to µs.
func buildAttributes(r build.Run, attrs []*common.KeyValue) []*common.KeyValue {
	counter := func(key string, n int64) {
		if n > 0 {
			attrs = append(attrs, number("resonance."+key, n))
		}
	}
	duration := func(key string, d time.Duration) {
		if d > 0 {
			attrs = append(attrs, number("resonance."+key, d.Microseconds()))
		}
	}
	counter("upload_bytes", r.Upload.Bytes)
	counter("upload_files", r.Upload.Files)
	counter("download_bytes", r.Download.Bytes)
	counter("download_files", r.Download.Files)
	duration("total_us", r.Total)
	duration("provision_us", r.ExportProvision)
	if s := r.Shared; s != nil {
		duration("cache_lookup_us", s.Lookup)
		duration("cache_publish_us", s.Publish)
		counter("cache_read_bytes", s.Read)
		counter("cache_write_bytes", s.Written)
	}
	if r.CacheHit != nil {
		cache := "miss"
		if *r.CacheHit {
			cache = "hit"
		}
		attrs = append(attrs, text("resonance.cache", cache))
	} else if s := r.Shared; s != nil && (s.Status == "hit" || s.Status == "miss") {
		attrs = append(attrs, text("resonance.cache", s.Status))
	}
	if r.TrackWorkspace {
		workspace := "warm"
		if r.ColdWorkspace {
			workspace = "cold"
		}
		attrs = append(attrs, text("resonance.workspace", workspace))
	}
	switch r.Status {
	case "failed", "interrupted", "cancelled":
		attrs = append(attrs, text("resonance.termination", r.Status))
		phase := map[string]string{
			build.Preparing: "prepare", build.Queued: "queue", build.Syncing: "sync",
			build.Running: "execute", build.Retrieving: "retrieve",
		}[r.FailedPhase]
		if phase != "" {
			attrs = append(attrs, text("resonance.failed_phase", phase))
		}
	}
	return attrs
}

var ErrCredential = errors.New("cannot read Nova service token; check the ingest.caelurium.dev / nova entry in Keychain or Secret Service")

func credential(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	switch runtime.GOOS {
	case "darwin":
		return exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-s", "ingest.caelurium.dev", "-a", "nova", "-w").Output()
	case "linux":
		return exec.CommandContext(ctx, "/usr/bin/secret-tool", "lookup", "service", "ingest.caelurium.dev", "account", "nova").Output()
	default:
		return nil, ErrCredential
	}
}

func client() *http.Client {
	return &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func Send(ctx context.Context, runs []build.Run, project string, builders bool) (int, error) {
	return send(ctx, client(), runs, project, builders, credential, nil)
}

type queueHealth struct {
	sinceMS, failures int64
	depth             int
}

func SendQueued(ctx context.Context, runs []build.Run, project string, builders bool, pending int, sinceMS, failures int64) error {
	h := queueHealth{sinceMS, failures, max(0, pending-len(runs))}
	_, err := send(ctx, client(), runs, project, builders, credential, &h)
	return err
}

func (h queueHealth) attach(req *http.Request, samples []int64, size int) {
	const safe = 1<<53 - 1
	now := time.Now().UnixMilli()
	if h.sinceMS <= 0 || h.sinceMS > now || now > safe || h.failures < 0 || h.failures > safe ||
		h.depth < 0 || h.depth > 128 || len(samples) == 0 || len(samples) > 256 {
		return
	}
	slices.Sort(samples)
	// Nearest rank: ceil(0.95*n), converted to a zero-based index.
	p95 := samples[(95*len(samples)-1)/100]
	data, err := json.Marshal(struct {
		Version int   `json:"v"`
		At      int64 `json:"at_ms"`
		Since   int64 `json:"since_ms"`
		Depth   int   `json:"depth"`
		Errors  int64 `json:"errors"`
		Samples int   `json:"samples"`
		P95     int64 `json:"p95_us"`
		Bytes   int   `json:"bytes"`
	}{1, now, h.sinceMS, h.depth, h.failures, len(samples), min(p95, safe), size})
	if err == nil && len(data) <= 512 {
		req.Header.Set("X-Resonance-Health", string(data))
	}
}

func send(ctx context.Context, c *http.Client, runs []build.Run, project string, builders bool, lookup func(context.Context) ([]byte, error), health *queueHealth) (int, error) {
	scope := &trace.ScopeSpans{}
	version := int64(1)
	var samples []int64
	if health != nil {
		version = 3
		samples = make([]int64, 0, min(len(runs), 256))
	}
	for _, r := range runs {
		var start time.Time
		if health != nil {
			start = time.Now()
		}
		phases := spans(r, project, builders)
		if health != nil && len(phases) > 0 {
			phases[0].Attributes = buildAttributes(r, phases[0].Attributes)
		}
		scope.Spans = append(scope.Spans, phases...)
		if health != nil && len(samples) < 256 {
			samples = append(samples, time.Since(start).Microseconds())
		}
	}
	if len(scope.Spans) == 0 {
		return 0, nil
	}
	// TracesData has the OTLP ExportTraceServiceRequest wire layout, without a gRPC dependency.
	payload, err := proto.Marshal(&trace.TracesData{ResourceSpans: []*trace.ResourceSpans{{
		Resource:   &resource.Resource{Attributes: []*common.KeyValue{text("service.name", "nova"), number("resonance.version", version)}},
		ScopeSpans: []*trace.ScopeSpans{scope},
	}}})
	if err != nil || len(payload) > 128*1024 || len(scope.Spans) > 512 {
		return 0, fmt.Errorf("cannot encode Resonance batch; reduce --limit")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	raw, err := lookup(ctx)
	token := strings.TrimSuffix(string(raw), "\n")
	client, secret, ok := strings.Cut(token, ":")
	if err != nil || !ok || client == "" || secret == "" || strings.ContainsAny(token, " \t\r\n") {
		return 0, ErrCredential
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("CF-Access-Client-Id", client)
	req.Header.Set("CF-Access-Client-Secret", secret)
	if health != nil {
		health.attach(req, samples, len(payload))
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, fmt.Errorf("request to Resonance failed; check connectivity")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/x-protobuf" {
		return 0, fmt.Errorf("export to Resonance returned HTTP %d", resp.StatusCode)
	}
	return len(scope.Spans), nil
}
