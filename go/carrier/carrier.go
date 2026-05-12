package carrier

import (
	"io"
	"sync"
	"sync/atomic"

	"me.droid/tether/frame"
)

type StreamSink struct {
	Frames chan frame.Frame
	Closed chan struct{}
	once   sync.Once
}

func (s *StreamSink) close() {
	s.once.Do(func() { close(s.Closed) })
}

type Carrier struct {
	rw       io.ReadWriteCloser
	writeMu  sync.Mutex
	streams  sync.Map // streamID -> *StreamSink
	nextID   uint32
	done     chan struct{}
	doneOnce sync.Once
}

func New(rw io.ReadWriteCloser) *Carrier {
	c := &Carrier{rw: rw, done: make(chan struct{})}
	go c.readLoop()
	return c
}

// Done returns a channel closed when the carrier connection is torn down
// (either remote disconnect, read error, or explicit Close).
func (c *Carrier) Done() <-chan struct{} { return c.done }

func (c *Carrier) NextStreamID() uint32 {
	return atomic.AddUint32(&c.nextID, 1)
}

func (c *Carrier) Register(id uint32) *StreamSink {
	s := &StreamSink{
		Frames: make(chan frame.Frame, 64),
		Closed: make(chan struct{}),
	}
	c.streams.Store(id, s)
	return s
}

func (c *Carrier) Unregister(id uint32) {
	if v, ok := c.streams.LoadAndDelete(id); ok {
		v.(*StreamSink).close()
	}
}

func (c *Carrier) Send(f frame.Frame) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return frame.Write(c.rw, f)
}

func (c *Carrier) Close() {
	c.streams.Range(func(_, v any) bool {
		v.(*StreamSink).close()
		return true
	})
	c.rw.Close()
	c.doneOnce.Do(func() { close(c.done) })
}

func (c *Carrier) readLoop() {
	defer c.Close()
	for {
		f, err := frame.Read(c.rw)
		if err != nil {
			return
		}
		v, ok := c.streams.Load(f.StreamID)
		if !ok {
			continue
		}
		s := v.(*StreamSink)
		select {
		case s.Frames <- f:
		case <-s.Closed:
		}
	}
}
