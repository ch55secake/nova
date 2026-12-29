// Package build tracks one invocation independently of its output and storage.
package build

import (
	"context"
	"time"
)

const (
	Preparing  = "preparing"
	Queued     = "queued"
	Syncing    = "syncing"
	Running    = "running"
	Retrieving = "retrieving"
)

type Transfer struct {
	Files int64
	Bytes int64
}

// Usage describes one process invocation, including CPU charged for waited
// children. MaxRSS is the OS high-water mark, not a sum across processes.
type Usage struct {
	Setup     time.Duration `json:"setup_ns"`
	Wall      time.Duration `json:"process_ns"`
	CPU       time.Duration `json:"cpu_ns"`
	MaxRSS    int64         `json:"max_rss_bytes"`
	Pressure  bool          `json:"memory_pressure"`
	CargoSeed bool          `json:"cargo_seeded,omitempty"`
	Sccache   bool          `json:"sccache_configured,omitempty"`
}

type Artifact struct {
	Path string
	Size int64
}

type SharedResult struct {
	Published bool          `json:"published"`
	Status    string        `json:"status"`
	Lookup    time.Duration `json:"lookup_ns"`
	Publish   time.Duration `json:"publish_ns"`
	Read      int64         `json:"read_bytes"`
	Written   int64         `json:"written_bytes"`
}

// Admission records the first queue snapshot and last offer from one builder.
type Admission struct {
	Builder    string `json:"builder"`
	Status     string `json:"status"`
	Limit      int    `json:"limit,omitempty"`
	Used       int    `json:"used,omitempty"`
	Ahead      int    `json:"ahead,omitempty"`
	OtherHosts int    `json:"other_hosts,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Failure    string `json:"failure,omitempty"`
}

type Run struct {
	Usage          *Usage
	Shared         *SharedResult
	TrackWorkspace bool
	Hint           WorkspaceHint
	ColdWorkspace  bool
	Affinity       *Affinity
	Admissions     []Admission

	Profile        bool
	Spans          []Span
	Session        string
	ExportTask     string `json:"-"`
	CacheHit       *bool
	Bench          *Benchmark
	ID             int64
	Started        time.Time
	Project        string
	Root           string
	RemoteRoot     string
	Dir            string
	Workspace      string
	RepositoryID   string `json:"-"`
	RepositoryName string `json:"-"`
	MaxJobs        int
	Builder        string
	Platform       string
	Branch         string
	Head           string
	Dirty          bool
	Argv           []string

	Status      string
	FailedPhase string
	ExitCode    *int
	Queue       time.Duration
	Sync        time.Duration
	Execution   time.Duration
	Retrieval   time.Duration
	Total       time.Duration
	Upload      Transfer
	Download    Transfer
	Artifacts   []Artifact

	ExportProvision time.Duration `json:"-"`

	OnPhase func(*Run) error
	phaseAt time.Time
}

type Benchmark struct {
	Count                  int
	Edit, Probe, TargetEnv string
	Toolchain              string
	Samples                [3][]time.Duration
}

func (r *Run) Enter(phase string) error {
	r.transition(phase)
	if r.OnPhase != nil {
		return r.OnPhase(r)
	}
	return nil
}

func (r *Run) transition(phase string) {
	now := time.Now()
	elapsed := now.Sub(r.phaseAt)
	switch r.Status {
	case Queued:
		// When a reservation succeeds the worker reports the actual lock
		// wait, excluding connection setup and workspace preparation.
		if phase != Syncing {
			r.Queue = elapsed
		}
	case Syncing:
		r.Sync = elapsed
	case Running:
		// Use the worker's process duration when it returned a result.
		// On disconnect we only know the time observed by the client.
		if r.Execution == 0 {
			r.Execution = elapsed
		}
	case Retrieving:
		r.Retrieval = elapsed
	}
	r.Total = now.Sub(r.Started)
	r.Status, r.phaseAt = phase, now
}

func (r *Run) Finish(ctx context.Context, err error, interrupted bool) {
	status := "succeeded"
	switch {
	case ctx.Err() != nil:
		status = "cancelled"
		code := 130
		r.ExitCode = &code
	case interrupted:
		status = "interrupted"
	case err != nil:
		status = "failed"
	}
	if status != "succeeded" {
		r.FailedPhase = r.Status
	}
	r.transition(status)
}
