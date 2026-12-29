package worker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"time"
)

type demand struct {
	Group string
	Since int64
	Short bool
}

// Register only on the first poll, after the client has confirmed contention
// across the fleet. The ticket lock proves liveness; all ages use this
// builder's clock. Updating the ticket and scanning it use the admission gate.
func (q *waiter) pressure(slots string, query PressureQuery, now time.Time) (time.Duration, error) {
	if q.Origin == "" || q.ticket == nil {
		return 0, nil
	}
	if query.Group == "" || query.Minimum < 2 {
		if q.Demand == nil {
			return 0, nil
		}
		q.Demand = nil
		return 0, q.updateTicket()
	}
	if q.Demand == nil || q.Demand.Group != query.Group {
		q.Demand = &demand{Group: query.Group, Since: now.UnixNano(), Short: query.Short}
		if err := q.updateTicket(); err != nil {
			return 0, err
		}
	}
	entries, err := os.ReadDir(slots)
	if err != nil {
		return 0, err
	}
	var starts []int64
	var first string
	counts := make(map[string]int)
	for _, entry := range entries {
		if _, ok := ticketNumber(entry.Name()); !ok {
			continue
		}
		req := &q.queueRequest
		if entry.Name() != filepath.Base(q.ticket.Name()) {
			req, err = liveRequest(filepath.Join(slots, entry.Name()))
			if err != nil {
				return 0, err
			}
		}
		if req == nil || req.Demand == nil || req.Demand.Group != query.Group {
			continue
		}
		starts = append(starts, req.Demand.Since)
		counts[req.Origin]++
		// A host already at the threshold can start through its local
		// policy. Don't also trigger a shared start on a second machine.
		if counts[req.Origin] >= query.Minimum {
			return 0, nil
		}
		if first == "" && !req.Demand.Short {
			first = req.Origin
		}
	}
	// Only the oldest eligible origin acts on split pressure. Its local
	// provider lock still serializes concurrent requests from that host.
	if first != q.Origin || len(starts) < query.Minimum {
		return 0, nil
	}
	slices.Sort(starts)
	return max(0, now.Sub(time.Unix(0, starts[query.Minimum-1]))), nil
}

func (q *waiter) updateTicket() error {
	data, err := json.Marshal(q.queueRequest)
	if err != nil {
		return err
	}
	if _, err := q.ticket.WriteAt(data, 0); err != nil {
		return err
	}
	return q.ticket.Truncate(int64(len(data)))
}
