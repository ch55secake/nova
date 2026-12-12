package worker

import (
	"time"

	"github.com/ch55secake/nova/internal/workspace"
)

const Protocol = 5

type Hello struct {
	Protocol int      `json:"protocol"`
	Platform string   `json:"platform"`
	Capacity Capacity `json:"capacity"`
}

type Request struct {
	Protocol  int                `json:"protocol"`
	Argv      []string           `json:"argv"`
	Source    workspace.Manifest `json:"source"`
	MaxJobs   int                `json:"max_jobs"` // zero selects automatic capacity
	Artifacts []string           `json:"artifacts,omitempty"`
}

// Ready is sent only once the reservation is held and the workspace is
// prepared. The worker waits for explicit confirmation before execution.
type Ready struct {
	Root    string        `json:"root"`
	Replica int           `json:"replica"`
	MaxJobs int           `json:"max_jobs"`
	NeedGit bool          `json:"need_git"`
	Queue   time.Duration `json:"queue_ns"`
}

type Start struct {
	Synced bool `json:"synced"`
}

// Byte slices use JSON's base64 encoding so partial UTF-8 and binary output
// survive arbitrary chunk boundaries.
type Event struct {
	Type      string        `json:"type"`
	Data      []byte        `json:"data,omitempty"`
	Code      int           `json:"code,omitempty"`
	Execution time.Duration `json:"execution_ns,omitempty"`
}
