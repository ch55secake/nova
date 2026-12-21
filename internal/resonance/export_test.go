package resonance

import (
	"bytes"
	"context"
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
	if n, err := send(t.Context(), nil, nil, "demo", false, lookup); n != 0 || err != nil {
		t.Fatal("empty export requested credentials")
	}
	r := build.Run{Started: time.Unix(100, 0), Status: "succeeded", Execution: time.Second}
	if _, err := send(t.Context(), nil, []build.Run{r}, "demo", false, lookup); err != ErrCredential {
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
		n, err := send(t.Context(), c, []build.Run{r}, "demo", false, syntheticToken)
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
	_, err := send(ctx, c, []build.Run{r}, "demo", true, syntheticToken)
	if err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("expected a sanitized error")
	}
}
