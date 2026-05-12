package main

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	liveWindow = 5 // seconds of bps averaging
	maxErrors  = 50
)

type bucketKey struct {
	Proto string
	Port  int
}

type counter struct {
	up   int64
	down int64
}

type Live struct {
	mu      sync.Mutex
	cumul   map[bucketKey]*counter
	history []map[bucketKey]counter // index 0 = oldest, len <= liveWindow+1
	errors  []ErrEntry
	errIdx  int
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
	if len(l.history) > liveWindow+1 {
		l.history = l.history[1:]
	}
	l.mu.Unlock()
}

type LivePort struct {
	Port    int   `json:"port"`
	UpBps   int64 `json:"up_bps"`
	DownBps int64 `json:"down_bps"`
}

type LiveProto struct {
	UpBps   int64      `json:"up_bps"`
	DownBps int64      `json:"down_bps"`
	Ports   []LivePort `json:"ports"`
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
	WindowSecs   int                  `json:"window_secs"`
	Proto        map[string]LiveProto `json:"proto"`
	TopFlows     []TopFlow            `json:"top_flows"`
	ErrorsRecent []ErrEntry           `json:"errors_recent"`
}

// Snapshot computes per-(proto,port) bps over the most recent window
// (oldest snapshot in history vs newest). Falls back to lower window if
// we haven't accumulated liveWindow samples yet.
func (l *Live) Snapshot() LiveResp {
	l.mu.Lock()
	hist := l.history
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
	old := hist[0]
	newest := hist[len(hist)-1]
	dt := int64(len(hist) - 1)
	if dt <= 0 {
		return resp
	}
	resp.WindowSecs = int(dt)

	type aggKey struct {
		Proto string
		Port  int
	}
	deltas := map[aggKey]counter{}
	for k, n := range newest {
		o := old[bucketKey{Proto: k.Proto, Port: k.Port}]
		du := n.up - o.up
		dd := n.down - o.down
		if du < 0 {
			du = 0
		}
		if dd < 0 {
			dd = 0
		}
		if du == 0 && dd == 0 {
			continue
		}
		deltas[aggKey{Proto: k.Proto, Port: k.Port}] = counter{up: du / dt, down: dd / dt}
	}

	protoTotals := map[string]LiveProto{}
	for k, c := range deltas {
		p := protoTotals[k.Proto]
		p.UpBps += c.up
		p.DownBps += c.down
		p.Ports = append(p.Ports, LivePort{Port: k.Port, UpBps: c.up, DownBps: c.down})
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
	return resp
}
