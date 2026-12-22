package resonance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ch55secake/nova/internal/build"
	trace "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func syntheticToken(context.Context) ([]byte, error) {
	return []byte("id:private-secret\n"), nil
}

func TestCredentialBoundary(t *testing.T) {
	lookup := func(context.Context) ([]byte, error) {
		return []byte("id:private-secret\nunexpected"), nil
	}
	if n, err := send(t.Context(), nil, nil, "demo", false, lookup, &queueHealth{}); n != 0 || err != nil {
		t.Fatal("empty export requested credentials")
	}
	r := build.Run{Started: time.Unix(100, 0), Status: "succeeded", Execution: time.Second}
	if _, err := send(t.Context(), nil, []build.Run{r}, "demo", false, lookup, &queueHealth{}); err != ErrCredential {
		t.Fatal("invalid credential did not fail closed")
	}
}

func TestHistoryReplay(t *testing.T) {
	r := build.Run{ID: 7, Started: time.Unix(100, 0), Status: "failed", Builder: "private-builder", Session: "private-session",
		Project: "private-name", Argv: []string{"cargo", "test", "private-argument"}, Queue: time.Millisecond, Execution: time.Second}
	var first []byte
	c := &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != endpoint || req.Method != "POST" || req.Header.Get("CF-Access-Client-Secret") != "private-secret" || req.Header.Get("Content-Type") != "application/x-protobuf" {
			t.Fatal("incorrect destination or authentication")
		}
		body, err := io.ReadAll(req.Body)
		if req.Header.Get("X-Resonance-Health") != "" {
			t.Fatal("manual replay sent queue diagnostics")
		}
		if err != nil || bytes.Contains(body, []byte("private")) {
			t.Fatal("unexpected request data")
		}
		if first != nil && !bytes.Equal(body, first) {
			t.Fatal("replay changed span IDs")
		}
		first = body
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/x-protobuf"}}, Body: http.NoBody}, nil
	})}
	for range 2 {
		n, err := send(t.Context(), c, []build.Run{r}, "demo", false, syntheticToken, nil)
		if err != nil || n != 2 {
			t.Fatalf("sent %d: %v", n, err)
		}
	}
	var data trace.TracesData
	if err := proto.Unmarshal(first, &data); err != nil {
		t.Fatal(err)
	}
	sp := data.ResourceSpans[0].ScopeSpans[0].Spans
	if sp[0].Name != "queue" || sp[1].Name != "execute" || sp[0].EndTimeUnixNano != sp[1].StartTimeUnixNano ||
		sp[1].EndTimeUnixNano-sp[1].StartTimeUnixNano != uint64(time.Second) || bytes.Equal(sp[0].SpanId, sp[1].SpanId) {
		t.Fatal("incorrect phase timing or identity")
	}
	r.Status = build.Running
	if len(spans(r, "demo", true)) != 0 {
		t.Fatal("exported an unfinished build")
	}
}

func TestHandoff(t *testing.T) {
	r := build.Run{Started: time.Unix(100, 0), Status: "succeeded", Execution: time.Second,
		Head: strings.Repeat("a", 40), ExportTask: strings.Repeat("b", 32)}
	for _, dirty := range []bool{false, true} {
		r.Dirty = dirty
		attrs := map[string]string{}
		for _, a := range spans(r, "demo", false)[0].Attributes {
			attrs[a.Key] = a.Value.GetStringValue()
		}
		if attrs["resonance.task"] != r.ExportTask || (attrs["resonance.commit"] == r.Head) == dirty {
			t.Fatal("incorrect handoff attributes")
		}
	}
}

func TestSlowCollector(t *testing.T) {
	c := &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	r := build.Run{Started: time.Unix(100, 0), Status: "succeeded", Execution: time.Second}
	_, err := send(ctx, c, []build.Run{r}, "demo", true, syntheticToken, nil)
	if err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("expected a sanitized error")
	}
}

func TestQueueHealth(t *testing.T) {
	runs := syntheticBatch(32)
	start := time.Now().UnixMilli()
	h := queueHealth{start, 3, 96}
	requests := 0
	c := &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
		requests++
		values := req.Header.Values("X-Resonance-Health")
		if len(values) != 1 || len(values[0]) > 512 || strings.ContainsAny(values[0], " \t\r\n") {
			t.Fatalf("bad header: %q", values)
		}
		body, err := io.ReadAll(req.Body)
		var fields map[string]int64
		if err != nil || json.Unmarshal([]byte(values[0]), &fields) != nil || len(fields) != 8 {
			t.Fatalf("bad report: %q", values)
		}
		for k, want := range map[string]int64{"v": 1, "since_ms": start, "errors": 3, "depth": 96, "samples": 32, "bytes": int64(len(body))} {
			if fields[k] != want {
				t.Fatalf("%s: %v", k, fields)
			}
		}
		if p, ok := fields["p95_us"]; !ok || p < 0 || fields["at_ms"] < start || fields["at_ms"] > time.Now().UnixMilli() {
			t.Fatalf("bad timing: %v", fields)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/x-protobuf"}}, Body: http.NoBody}, nil
	})}
	if _, err := send(t.Context(), c, runs, "demo", false, syntheticToken, &h); err != nil || requests != 1 {
		t.Fatalf("requests: %d, %v", requests, err)
	}
}

func TestHealthRank(t *testing.T) {
	req := &http.Request{Header: make(http.Header)}
	h := queueHealth{sinceMS: 1}
	h.attach(req, []int64{500, 19, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18}, 100)
	if !strings.Contains(req.Header.Get("X-Resonance-Health"), `"p95_us":19,`) {
		t.Fatal(req.Header)
	}
	req.Header = make(http.Header)
	h.failures = 1 << 53
	h.attach(req, []int64{0}, 100)
	if len(req.Header) != 0 {
		t.Fatal("unsafe integer sent")
	}
}

func syntheticBatch(n int) []build.Run {
	runs := make([]build.Run, n)
	for i := range runs {
		runs[i] = build.Run{ID: int64(i + 1), Started: time.Unix(100, 0), Status: "succeeded",
			Argv: []string{"go", "test", "private-argument"}, Queue: time.Millisecond, Execution: time.Second}
	}
	return runs
}

func BenchmarkQueueHealth(b *testing.B) {
	offline := errors.New("offline")
	for _, scenario := range []struct {
		name    string
		n       int
		offline bool
	}{{"single", 1, false}, {"full", 32, false}, {"full-offline", 32, true}} {
		runs := syntheticBatch(scenario.n)
		c := &http.Client{Transport: transport(func(req *http.Request) (*http.Response, error) {
			if scenario.offline {
				return nil, offline
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/x-protobuf"}}, Body: http.NoBody}, nil
		})}
		for _, mode := range []string{"off", "on"} {
			b.Run(scenario.name+"/"+mode, func(b *testing.B) {
				var h *queueHealth
				if mode == "on" {
					h = &queueHealth{time.Now().UnixMilli(), 1, 128 - len(runs)}
				}
				ctx := b.Context()
				for b.Loop() {
					if _, err := send(ctx, c, runs, "demo", false, syntheticToken, h); (err != nil) != scenario.offline {
						b.Fatalf("unexpected delivery result: %v", err)
					}
				}
			})
		}
	}
}
