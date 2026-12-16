package build

import "time"

// WorkspaceHint contains opaque worker observations, never command output.
// Generation changes when the replica is evicted. It is not a cache hit.
type WorkspaceHint struct {
	Tools      string
	Generation string
}

type Affinity struct {
	Primary, Fallback                string
	PrimaryCost, FallbackCost, Queue time.Duration
	Limit                            time.Duration
	Reason                           string
	Waited                           time.Duration
}
