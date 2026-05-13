package main

import (
	"encoding/json"
	"net/http"
	"sort"
	"sync"
	"time"
)

type Flow struct {
	FlowID         uint32 `json:"flow_id"`
	Proto          string `json:"proto"`
	Dst            string `json:"dst"`
	StartedMs      int64  `json:"started_ms"`
	DurationMs     int64  `json:"duration_ms"`
	BytesUp        int64  `json:"bytes_up"`
	BytesDown      int64  `json:"bytes_down"`
	ConnectMs      int64  `json:"connect_ms"`
	FirstByteMs    int64  `json:"first_byte_ms"`
	Error          string `json:"error,omitempty"`
}

type FlowRecorder struct {
	mu       sync.Mutex
	buf      []Flow
	capacity int
}

func NewFlowRecorder(capacity int) *FlowRecorder {
	return &FlowRecorder{capacity: capacity, buf: make([]Flow, 0, capacity)}
}

func (r *FlowRecorder) Add(f Flow) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.buf) >= r.capacity {
		r.buf = r.buf[1:]
	}
	r.buf = append(r.buf, f)
}

func (r *FlowRecorder) Snapshot() []Flow {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Flow, len(r.buf))
	copy(out, r.buf)
	return out
}

type DestSummary struct {
	Dst           string         `json:"dst"`
	Count         int            `json:"count"`
	BytesUp       int64          `json:"bytes_up"`
	BytesDown     int64          `json:"bytes_down"`
	ConnectP50    int64          `json:"connect_p50"`
	ConnectP95    int64          `json:"connect_p95"`
	ConnectP99    int64          `json:"connect_p99"`
	FirstByteP50  int64          `json:"first_byte_p50"`
	FirstByteP95  int64          `json:"first_byte_p95"`
	Errors        map[string]int `json:"errors"`
}

type Summary struct {
	PerDest []DestSummary `json:"per_dest"`
}

func summarize(flows []Flow) Summary {
	groups := map[string][]Flow{}
	for _, f := range flows {
		groups[f.Dst] = append(groups[f.Dst], f)
	}
	out := Summary{}
	for dst, fs := range groups {
		var conn, fb []int64
		for _, f := range fs {
			if f.ConnectMs >= 0 {
				conn = append(conn, f.ConnectMs)
			}
			if f.FirstByteMs >= 0 {
				fb = append(fb, f.FirstByteMs)
			}
		}
		sort.Slice(conn, func(i, j int) bool { return conn[i] < conn[j] })
		sort.Slice(fb, func(i, j int) bool { return fb[i] < fb[j] })
		var bytesUp, bytesDown int64
		errs := map[string]int{}
		for _, f := range fs {
			bytesUp += f.BytesUp
			bytesDown += f.BytesDown
			if f.Error != "" {
				errs[f.Error]++
			}
		}
		out.PerDest = append(out.PerDest, DestSummary{
			Dst:          dst,
			Count:        len(fs),
			BytesUp:      bytesUp,
			BytesDown:    bytesDown,
			ConnectP50:   pct(conn, 0.50),
			ConnectP95:   pct(conn, 0.95),
			ConnectP99:   pct(conn, 0.99),
			FirstByteP50: pct(fb, 0.50),
			FirstByteP95: pct(fb, 0.95),
			Errors:       errs,
		})
	}
	return out
}

func pct(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return -1
	}
	idx := int(float64(len(sorted)-1) * p)
	return sorted[idx]
}

// topFlowsByBytes returns up to n flows whose `started_ms` is within the
// last `windowSecs` seconds, sorted by total bytes transferred descending.
func topFlowsByBytes(all []Flow, n int, windowSecs int64) []TopFlow {
	cutoff := time.Now().UnixMilli() - windowSecs*1000
	window := make([]Flow, 0, len(all))
	for _, f := range all {
		if f.StartedMs >= cutoff {
			window = append(window, f)
		}
	}
	sort.Slice(window, func(i, j int) bool {
		return (window[i].BytesUp + window[i].BytesDown) > (window[j].BytesUp + window[j].BytesDown)
	})
	if n > len(window) {
		n = len(window)
	}
	out := make([]TopFlow, 0, n)
	for _, f := range window[:n] {
		if f.BytesUp == 0 && f.BytesDown == 0 {
			continue
		}
		out = append(out, TopFlow{
			Dst:       f.Dst,
			Proto:     f.Proto,
			BytesUp:   f.BytesUp,
			BytesDown: f.BytesDown,
		})
	}
	return out
}

type StatsServer struct {
	rec  *FlowRecorder
	live *Live
}

func NewStatsServer(rec *FlowRecorder, live *Live) *StatsServer {
	return &StatsServer{rec: rec, live: live}
}

func (s *StatsServer) Serve(addr string) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/stats", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(s.rec.Snapshot())
	})
	mux.HandleFunc("/summary", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(summarize(s.rec.Snapshot()))
	})
	mux.HandleFunc("/live", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		snap := s.live.Snapshot()
		snap.TopFlows = topFlowsByBytes(s.rec.Snapshot(), 10, 15*60)
		json.NewEncoder(w).Encode(snap)
	})
	return http.ListenAndServe(addr, mux)
}
