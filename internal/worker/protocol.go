package worker

import (
	"time"

	"github.com/ch55secake/nova/internal/build"
	"github.com/ch55secake/nova/internal/config"
	"github.com/ch55secake/nova/internal/delta"
	"github.com/ch55secake/nova/internal/workspace"
)

const Protocol = 20

type Hello struct {
	Protocol int      `json:"protocol"`
	Platform string   `json:"platform"`
	Capacity Capacity `json:"capacity"`
}

type Request struct {
	Origin         string              `json:"origin,omitempty"`
	Light          build.WorkspaceHint `json:"light,omitzero"`
	Shared         *config.SharedCache `json:"shared,omitempty"`
	TrackWorkspace bool                `json:"track_workspace,omitempty"`
	Tools          []string            `json:"tools,omitempty"`

	Profile   bool               `json:"profile,omitempty"`
	Storage   config.Storage     `json:"storage"`
	Bench     *build.Benchmark   `json:"bench,omitempty"`
	Protocol  int                `json:"protocol"`
	Argv      []string           `json:"argv"`
	Source    workspace.Manifest `json:"source"`
	MaxJobs   int                `json:"max_jobs"` // zero selects automatic capacity
	Fallback  bool               `json:"fallback,omitempty"`
	Artifacts []string           `json:"artifacts,omitempty"`
}

// Busy is sent once, while the worker continues waiting. Only the worker
// chosen by the client receives the file inventory and can change its tree.
type Offer string

type SlotOffer struct {
	Status    Offer               `json:"status"`
	Hint      build.WorkspaceHint `json:"hint"`
	Queue     QueueInfo           `json:"queue,omitzero"`
	Sustained time.Duration       `json:"sustained_ns,omitempty"`
}

type QueueInfo struct {
	Limit      int    `json:"limit"`
	Used       int    `json:"used"`
	Ahead      int    `json:"ahead"`
	OtherHosts int    `json:"other_hosts,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

const (
	Busy        Offer = "busy"
	Pressure    Offer = "pressure"
	Reserved    Offer = "reserved"
	Unavailable Offer = "unavailable"
	LowSpace    Offer = "low_space"
	MissingTool Offer = "missing_tool"
)

// The client polls only after all permanent candidates have declined or
// queued. An empty group withdraws demand without losing the queue ticket.
type PressureQuery struct {
	Group   string `json:"group"`
	Minimum int    `json:"minimum"`
	Short   bool   `json:"short,omitempty"`
}

type Prepare struct {
	Pressure *PressureQuery `json:"pressure,omitempty"`
	Give     []string       `json:"give,omitempty"`
	Take     []string       `json:"take,omitempty"`
	Files    []string       `json:"files"`
	Index    *string        `json:"index,omitempty"`
	// When requested, one byte vector follows Ready, in Files order.
	Compare bool `json:"compare,omitempty"`
}

// Ready is sent only once the reservation is held and the workspace is
// prepared. The worker waits for explicit confirmation before execution.
type Ready struct {
	GraphHit   bool          `json:"graph_hit,omitempty"`
	Generation string        `json:"generation,omitempty"`
	Root       string        `json:"root"`
	Replica    int           `json:"replica"`
	MaxJobs    int           `json:"max_jobs"`
	NeedGit    bool          `json:"need_git"`
	Queue      time.Duration `json:"queue_ns"`
}

type Start struct {
	Synced bool `json:"synced"`
}

// Byte slices use JSON's base64 encoding so partial UTF-8 and binary output
// survive arbitrary chunk boundaries.
type Event struct {
	Usage     *build.Usage        `json:"usage,omitempty"`
	File      *delta.File         `json:"file,omitempty"`
	Shared    *build.SharedResult `json:"shared,omitempty"`
	Spans     []build.Span        `json:"spans,omitempty"`
	CacheHit  *bool               `json:"artifact_cache_hit,omitempty"`
	Bench     *build.Benchmark    `json:"bench,omitempty"`
	Type      string              `json:"type"`
	Data      []byte              `json:"data,omitempty"`
	Code      int                 `json:"code,omitempty"`
	Execution time.Duration       `json:"execution_ns,omitempty"`
}
