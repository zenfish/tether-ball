package main

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	liveWindow  = 5  // seconds of bps averaging (current rate)
	sparkLength = 60 // seconds of sparkline history
	maxErrors   = 50
)

type bucketKey struct {
	Proto string
	Port  int
}

type counter struct {
	up   int64
	down int64
}

type totalSnap struct {
	up, down int64
}

type Live struct {
	mu        sync.Mutex
	cumul     map[bucketKey]*counter
	cumulUp   atomic.Int64
	cumulDown atomic.Int64
	history   []map[bucketKey]counter // per-(proto,port) ring
	totals    []totalSnap             // overall ring for sparkline (len <= sparkLength+1)
	errors    []ErrEntry
	errIdx    int
}

type ErrEntry struct {
	Ts    int64  `json:"ts"`
	Dst   string `json:"dst"`
	Proto string `json:"proto"`
	Error string `json:"error"`
}

func NewLive() *Live {
	l := &Live{
		cumul:   make(map[bucketKey]*counter),
		history: nil,
		errors:  make([]ErrEntry, 0, maxErrors),
	}
	go l.tickLoop()
	return l
}

func (l *Live) AddBytes(proto string, port int, up, down int64) {
	if up == 0 && down == 0 {
		return
	}
	k := bucketKey{Proto: proto, Port: port}
	l.mu.Lock()
	c, ok := l.cumul[k]
	if !ok {
		c = &counter{}
		l.cumul[k] = c
	}
	l.mu.Unlock()
	atomic.AddInt64(&c.up, up)
	atomic.AddInt64(&c.down, down)
	l.cumulUp.Add(up)
	l.cumulDown.Add(down)
}

func (l *Live) AddError(proto, dst, errStr string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := ErrEntry{Ts: time.Now().Unix(), Dst: dst, Proto: proto, Error: errStr}
	if len(l.errors) < maxErrors {
		l.errors = append(l.errors, e)
	} else {
		l.errors[l.errIdx] = e
		l.errIdx = (l.errIdx + 1) % maxErrors
	}
}

func (l *Live) tickLoop() {
	t := time.NewTicker(1 * time.Second)
	defer t.Stop()
	for range t.C {
		l.snapshotTick()
	}
}

func (l *Live) snapshotTick() {
	snap := make(map[bucketKey]counter, len(l.cumul))
	l.mu.Lock()
	for k, c := range l.cumul {
		snap[k] = counter{
			up:   atomic.LoadInt64(&c.up),
			down: atomic.LoadInt64(&c.down),
		}
	}
	l.history = append(l.history, snap)
	if len(l.history) > sparkLength+1 {
		l.history = l.history[1:]
	}
	l.totals = append(l.totals, totalSnap{
		up:   l.cumulUp.Load(),
		down: l.cumulDown.Load(),
	})
	if len(l.totals) > sparkLength+1 {
		l.totals = l.totals[1:]
	}
	l.mu.Unlock()
}

type LivePort struct {
	Port        int   `json:"port"`
	UpBps       int64 `json:"up_bps"`
	DownBps     int64 `json:"down_bps"`
	PeakUpBps   int64 `json:"peak_up_bps"`
	PeakDownBps int64 `json:"peak_down_bps"`
}

type LiveProto struct {
	UpBps       int64      `json:"up_bps"`
	DownBps     int64      `json:"down_bps"`
	PeakUpBps   int64      `json:"peak_up_bps"`
	PeakDownBps int64      `json:"peak_down_bps"`
	Ports       []LivePort `json:"ports"`
}

type TopFlow struct {
	Dst       string `json:"dst"`       // "host:port" as given by client
	Proto     string `json:"proto"`     // tcp / udp / dns / quic
	BytesUp   int64  `json:"bytes_up"`
	BytesDown int64  `json:"bytes_down"`
}

type LiveResp struct {
	UpBps        int64                `json:"up_bps"`
	DownBps      int64                `json:"down_bps"`
	PeakUpBps    int64                `json:"peak_up_bps"`
	PeakDownBps  int64                `json:"peak_down_bps"`
	WindowSecs   int                  `json:"window_secs"`
	Proto        map[string]LiveProto `json:"proto"`
	SparkUp      []int64              `json:"spark_up"`   // per-second up bps, len <= sparkLength
	SparkDown    []int64              `json:"spark_down"` // per-second down bps
	TopFlows     []TopFlow            `json:"top_flows"`
	ErrorsRecent []ErrEntry           `json:"errors_recent"`
}

// Snapshot computes per-(proto,port) bps over the most recent liveWindow
// seconds, plus a per-second sparkline of total bps over sparkLength seconds.
func (l *Live) Snapshot() LiveResp {
	l.mu.Lock()
	hist := append([]map[bucketKey]counter(nil), l.history...)
	totals := append([]totalSnap(nil), l.totals...)
	errsCopy := make([]ErrEntry, 0, len(l.errors))
	if l.errIdx == 0 || len(l.errors) < maxErrors {
		errsCopy = append(errsCopy, l.errors...)
	} else {
		errsCopy = append(errsCopy, l.errors[l.errIdx:]...)
		errsCopy = append(errsCopy, l.errors[:l.errIdx]...)
	}
	l.mu.Unlock()

	resp := LiveResp{Proto: map[string]LiveProto{}, ErrorsRecent: errsCopy}
	if len(hist) < 2 {
		return resp
	}

	// Per-proto bps over last liveWindow seconds.
	win := liveWindow
	if win > len(hist)-1 {
		win = len(hist) - 1
	}
	dt := int64(win)
	old := hist[len(hist)-1-win]
	newest := hist[len(hist)-1]
	resp.WindowSecs = win

	type aggKey struct{ Proto string; Port int }
	deltas := map[aggKey]counter{}
	for k, n := range newest {
		o := old[bucketKey{Proto: k.Proto, Port: k.Port}]
		du := n.up - o.up
		dd := n.down - o.down
		if du < 0 { du = 0 }
		if dd < 0 { dd = 0 }
		if du == 0 && dd == 0 { continue }
		deltas[aggKey{Proto: k.Proto, Port: k.Port}] = counter{up: du / dt, down: dd / dt}
	}

	// Per-(proto,port) peak over the full sparkLength window: walk consecutive
	// history pairs and track the max per-second bps.
	peaks := map[aggKey]counter{}
	for i := 1; i < len(hist); i++ {
		prev := hist[i-1]
		cur := hist[i]
		for k, n := range cur {
			o := prev[bucketKey{Proto: k.Proto, Port: k.Port}]
			du := n.up - o.up
			dd := n.down - o.down
			if du < 0 { du = 0 }
			if dd < 0 { dd = 0 }
			ak := aggKey{Proto: k.Proto, Port: k.Port}
			p := peaks[ak]
			if du > p.up { p.up = du }
			if dd > p.down { p.down = dd }
			peaks[ak] = p
		}
	}

	protoTotals := map[string]LiveProto{}
	for k, c := range deltas {
		p := protoTotals[k.Proto]
		p.UpBps += c.up
		p.DownBps += c.down
		pk := peaks[k]
		p.PeakUpBps += pk.up
		p.PeakDownBps += pk.down
		p.Ports = append(p.Ports, LivePort{
			Port: k.Port, UpBps: c.up, DownBps: c.down,
			PeakUpBps: pk.up, PeakDownBps: pk.down,
		})
		protoTotals[k.Proto] = p
	}
	for proto, lp := range protoTotals {
		sort.Slice(lp.Ports, func(i, j int) bool {
			return (lp.Ports[i].UpBps + lp.Ports[i].DownBps) > (lp.Ports[j].UpBps + lp.Ports[j].DownBps)
		})
		resp.Proto[proto] = lp
		resp.UpBps += lp.UpBps
		resp.DownBps += lp.DownBps
	}

	// Sparkline: per-second delta of totals across sparkLength window.
	if len(totals) >= 2 {
		for i := 1; i < len(totals); i++ {
			resp.SparkUp = append(resp.SparkUp, totals[i].up-totals[i-1].up)
			resp.SparkDown = append(resp.SparkDown, totals[i].down-totals[i-1].down)
		}
	}
	// Total peak = max over the 60s spark.
	for _, v := range resp.SparkUp {
		if v > resp.PeakUpBps {
			resp.PeakUpBps = v
		}
	}
	for _, v := range resp.SparkDown {
		if v > resp.PeakDownBps {
			resp.PeakDownBps = v
		}
	}
	return resp
}
