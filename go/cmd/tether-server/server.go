package main

import (
	"io"
	"log"
	"net"
	"strconv"
	"sync"
	"time"

	"me.droid/tether/frame"
)

type writer struct {
	mu  sync.Mutex
	out io.Writer
}

func (w *writer) Send(f frame.Frame) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return frame.Write(w.out, f)
}

type tcpStream struct {
	id   uint32
	w    *writer
	rec  *FlowRecorder
	live *Live
	host string
	port int
	conn net.Conn
	flow Flow
	mu   sync.Mutex
	done bool
}

func newTCPStream(id uint32, host string, port int, w *writer, rec *FlowRecorder, live *Live) *tcpStream {
	return &tcpStream{
		id: id, w: w, rec: rec, live: live, host: host, port: port,
		flow: Flow{
			FlowID: id, Proto: "tcp", Dst: host + ":" + strconv.Itoa(port),
			StartedMs: time.Now().UnixMilli(),
			ConnectMs: -1, FirstByteMs: -1,
		},
	}
}

func (s *tcpStream) open() {
	t0 := time.Now()
	c, err := net.DialTimeout("tcp", net.JoinHostPort(s.host, strconv.Itoa(s.port)), 10*time.Second)
	if err != nil {
		s.flow.Error = err.Error()
		s.flow.DurationMs = time.Since(t0).Milliseconds()
		s.rec.Add(s.flow)
		s.live.AddError("tcp", s.flow.Dst, err.Error())
		s.w.Send(frame.Frame{Type: frame.OpenErr, StreamID: s.id, Payload: []byte(err.Error())})
		return
	}
	s.conn = c
	s.flow.ConnectMs = time.Since(t0).Milliseconds()
	s.w.Send(frame.Frame{Type: frame.OpenAck, StreamID: s.id})

	go s.readPump()
}

func (s *tcpStream) readPump() {
	buf := make([]byte, 16384)
	startMark := time.Now()
	first := true
	for {
		n, err := s.conn.Read(buf)
		if n > 0 {
			if first {
				s.flow.FirstByteMs = time.Since(startMark).Milliseconds()
				first = false
			}
			s.flow.BytesDown += int64(n)
			s.live.AddBytes(protoOf("tcp", s.port), s.port, 0, int64(n))
			payload := make([]byte, n)
			copy(payload, buf[:n])
			s.w.Send(frame.Frame{Type: frame.TCPData, StreamID: s.id, Payload: payload})
		}
		if err != nil {
			break
		}
	}
	s.close()
}

func (s *tcpStream) onData(p []byte) {
	if s.conn == nil {
		return
	}
	if _, err := s.conn.Write(p); err != nil {
		s.close()
		return
	}
	s.flow.BytesUp += int64(len(p))
	s.live.AddBytes(protoOf("tcp", s.port), s.port, int64(len(p)), 0)
}

func (s *tcpStream) close() {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return
	}
	s.done = true
	s.mu.Unlock()
	if s.conn != nil {
		s.conn.Close()
	}
	s.flow.DurationMs = time.Now().UnixMilli() - s.flow.StartedMs
	s.rec.Add(s.flow)
	s.w.Send(frame.Frame{Type: frame.TCPClose, StreamID: s.id})
}

type udpStream struct {
	id      uint32
	w       *writer
	rec     *FlowRecorder
	live    *Live
	host    string
	port    int
	conn    *net.UDPConn
	flow    Flow
	lastUse time.Time
	mu      sync.Mutex
	done    bool
}

func newUDPStream(id uint32, host string, port int, w *writer, rec *FlowRecorder, live *Live) *udpStream {
	return &udpStream{
		id: id, w: w, rec: rec, live: live, host: host, port: port,
		flow: Flow{
			FlowID: id, Proto: "udp", Dst: host + ":" + strconv.Itoa(port),
			StartedMs: time.Now().UnixMilli(),
			ConnectMs: 0, FirstByteMs: -1,
		},
		lastUse: time.Now(),
	}
}

func (s *udpStream) open() {
	c, err := net.ListenUDP("udp", nil)
	if err != nil {
		s.flow.Error = err.Error()
		s.rec.Add(s.flow)
		s.live.AddError("udp", s.flow.Dst, err.Error())
		s.w.Send(frame.Frame{Type: frame.OpenErr, StreamID: s.id, Payload: []byte(err.Error())})
		return
	}
	s.conn = c
	s.w.Send(frame.Frame{Type: frame.OpenAck, StreamID: s.id})
	go s.readPump()
}

func (s *udpStream) readPump() {
	buf := make([]byte, 65535)
	for {
		s.conn.SetReadDeadline(time.Now().Add(1 * time.Second))
		n, _, err := s.conn.ReadFromUDP(buf)
		if n > 0 {
			s.lastUse = time.Now()
			if s.flow.FirstByteMs < 0 {
				s.flow.FirstByteMs = time.Now().UnixMilli() - s.flow.StartedMs
			}
			s.flow.BytesDown += int64(n)
			s.live.AddBytes(protoOf("udp", s.port), s.port, 0, int64(n))
			payload := make([]byte, n)
			copy(payload, buf[:n])
			s.w.Send(frame.Frame{Type: frame.UDPData, StreamID: s.id, Payload: payload})
		}
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				if time.Since(s.lastUse) > 60*time.Second {
					break
				}
				continue
			}
			break
		}
	}
	s.close()
}

func (s *udpStream) onData(p []byte) {
	if s.conn == nil {
		return
	}
	addr, err := net.ResolveUDPAddr("udp", net.JoinHostPort(s.host, strconv.Itoa(s.port)))
	if err != nil {
		return
	}
	if _, err := s.conn.WriteToUDP(p, addr); err != nil {
		s.close()
		return
	}
	s.lastUse = time.Now()
	s.flow.BytesUp += int64(len(p))
	s.live.AddBytes(protoOf("udp", s.port), s.port, int64(len(p)), 0)
}

// protoOf returns a "pseudo-protocol" label that calls out well-known services
// (DNS on port 53, QUIC on port 443/UDP) separately from generic TCP/UDP rows.
func protoOf(base string, port int) string {
	if port == 53 {
		return "dns"
	}
	if base == "udp" && port == 443 {
		return "quic"
	}
	return base
}

func (s *udpStream) close() {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return
	}
	s.done = true
	s.mu.Unlock()
	if s.conn != nil {
		s.conn.Close()
	}
	s.flow.DurationMs = time.Now().UnixMilli() - s.flow.StartedMs
	s.rec.Add(s.flow)
	s.w.Send(frame.Frame{Type: frame.UDPClose, StreamID: s.id})
}

type FrameServer struct {
	rec  *FlowRecorder
	live *Live
}

func NewFrameServer(rec *FlowRecorder, live *Live) *FrameServer {
	return &FrameServer{rec: rec, live: live}
}

func (fs *FrameServer) Serve(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	log.Printf("frame server listening on %s", addr)
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go fs.handle(c)
	}
}

func (fs *FrameServer) handle(c net.Conn) {
	defer c.Close()
	w := &writer{out: c}
	tcps := sync.Map{}
	udps := sync.Map{}

	defer func() {
		tcps.Range(func(_, v any) bool { v.(*tcpStream).close(); return true })
		udps.Range(func(_, v any) bool { v.(*udpStream).close(); return true })
	}()

	log.Printf("carrier connected from %s", c.RemoteAddr())
	for {
		f, err := frame.Read(c)
		if err != nil {
			log.Printf("carrier %s closed: %v", c.RemoteAddr(), err)
			return
		}
		switch f.Type {
		case frame.OpenTCP:
			host, port, err := frame.ParseHostPort(f.Payload)
			if err != nil {
				w.Send(frame.Frame{Type: frame.OpenErr, StreamID: f.StreamID, Payload: []byte(err.Error())})
				continue
			}
			s := newTCPStream(f.StreamID, host, port, w, fs.rec, fs.live)
			tcps.Store(f.StreamID, s)
			go s.open()
		case frame.TCPData:
			if v, ok := tcps.Load(f.StreamID); ok {
				v.(*tcpStream).onData(f.Payload)
			}
		case frame.TCPClose:
			if v, ok := tcps.LoadAndDelete(f.StreamID); ok {
				v.(*tcpStream).close()
			}
		case frame.OpenUDP:
			host, port, err := frame.ParseHostPort(f.Payload)
			if err != nil {
				w.Send(frame.Frame{Type: frame.OpenErr, StreamID: f.StreamID, Payload: []byte(err.Error())})
				continue
			}
			s := newUDPStream(f.StreamID, host, port, w, fs.rec, fs.live)
			udps.Store(f.StreamID, s)
			s.open()
		case frame.UDPData:
			if v, ok := udps.Load(f.StreamID); ok {
				v.(*udpStream).onData(f.Payload)
			}
		case frame.UDPClose:
			if v, ok := udps.LoadAndDelete(f.StreamID); ok {
				v.(*udpStream).close()
			}
		}
	}
}
