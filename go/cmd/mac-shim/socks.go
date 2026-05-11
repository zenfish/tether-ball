package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"me.droid/tether/carrier"
	"me.droid/tether/frame"
)

type StreamConn struct {
	id      uint32
	c       *carrier.Carrier
	sink    *carrier.StreamSink
	readBuf []byte
	closed  bool
	mu      sync.Mutex
}

func openTCP(c *carrier.Carrier, host string, port int) (*StreamConn, error) {
	id := c.NextStreamID()
	sink := c.Register(id)
	if err := c.Send(frame.Frame{Type: frame.OpenTCP, StreamID: id, Payload: frame.EncodeHostPort(host, port)}); err != nil {
		c.Unregister(id)
		return nil, err
	}
	select {
	case f := <-sink.Frames:
		switch f.Type {
		case frame.OpenAck:
			return &StreamConn{id: id, c: c, sink: sink}, nil
		case frame.OpenErr:
			c.Unregister(id)
			return nil, fmt.Errorf("remote: %s", string(f.Payload))
		default:
			c.Unregister(id)
			return nil, fmt.Errorf("unexpected frame type 0x%02x during open", byte(f.Type))
		}
	case <-time.After(15 * time.Second):
		c.Unregister(id)
		return nil, errors.New("open timeout")
	}
}

func (s *StreamConn) Read(p []byte) (int, error) {
	if len(s.readBuf) > 0 {
		n := copy(p, s.readBuf)
		s.readBuf = s.readBuf[n:]
		return n, nil
	}
	for {
		select {
		case f, ok := <-s.sink.Frames:
			if !ok {
				return 0, io.EOF
			}
			switch f.Type {
			case frame.TCPData:
				n := copy(p, f.Payload)
				if n < len(f.Payload) {
					s.readBuf = f.Payload[n:]
				}
				return n, nil
			case frame.TCPClose:
				return 0, io.EOF
			default:
				continue
			}
		case <-s.sink.Closed:
			return 0, io.EOF
		}
	}
}

func (s *StreamConn) Write(p []byte) (int, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	s.mu.Unlock()
	const max = 0xFFFF
	for off := 0; off < len(p); {
		end := off + max
		if end > len(p) {
			end = len(p)
		}
		if err := s.c.Send(frame.Frame{Type: frame.TCPData, StreamID: s.id, Payload: p[off:end]}); err != nil {
			return off, err
		}
		off = end
	}
	return len(p), nil
}

func (s *StreamConn) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	_ = s.c.Send(frame.Frame{Type: frame.TCPClose, StreamID: s.id})
	s.c.Unregister(s.id)
	return nil
}

func (s *StreamConn) LocalAddr() net.Addr                { return &net.TCPAddr{} }
func (s *StreamConn) RemoteAddr() net.Addr               { return &net.TCPAddr{} }
func (s *StreamConn) SetDeadline(time.Time) error        { return nil }
func (s *StreamConn) SetReadDeadline(time.Time) error    { return nil }
func (s *StreamConn) SetWriteDeadline(time.Time) error   { return nil }

// SOCKS5 UDP datagram header: [RSV:2][FRAG:1][ATYP:1][DST.ADDR][DST.PORT:2][DATA]

func parseUDPHeader(b []byte) (host string, port int, payloadOff int, err error) {
	if len(b) < 10 {
		return "", 0, 0, errors.New("udp packet too short")
	}
	if b[2] != 0 {
		return "", 0, 0, errors.New("udp fragmentation unsupported")
	}
	atyp := b[3]
	switch atyp {
	case 0x01:
		if len(b) < 4+4+2 {
			return "", 0, 0, errors.New("ipv4 truncated")
		}
		host = net.IP(b[4:8]).String()
		port = int(b[8])<<8 | int(b[9])
		return host, port, 10, nil
	case 0x03:
		ln := int(b[4])
		if len(b) < 5+ln+2 {
			return "", 0, 0, errors.New("domain truncated")
		}
		host = string(b[5 : 5+ln])
		port = int(b[5+ln])<<8 | int(b[6+ln])
		return host, port, 7 + ln, nil
	case 0x04:
		if len(b) < 4+16+2 {
			return "", 0, 0, errors.New("ipv6 truncated")
		}
		host = net.IP(b[4:20]).String()
		port = int(b[20])<<8 | int(b[21])
		return host, port, 22, nil
	}
	return "", 0, 0, fmt.Errorf("bad atyp %d", atyp)
}

func encodeUDPHeader(host string, port int, data []byte) []byte {
	if ip := net.ParseIP(host).To4(); ip != nil {
		out := make([]byte, 10+len(data))
		out[3] = 0x01
		copy(out[4:8], ip)
		out[8] = byte(port >> 8)
		out[9] = byte(port)
		copy(out[10:], data)
		return out
	}
	hb := []byte(host)
	out := make([]byte, 7+len(hb)+len(data))
	out[3] = 0x03
	out[4] = byte(len(hb))
	copy(out[5:], hb)
	out[5+len(hb)] = byte(port >> 8)
	out[6+len(hb)] = byte(port)
	copy(out[7+len(hb):], data)
	return out
}

type udpStream struct {
	id      uint32
	host    string
	port    int
	sink    *carrier.StreamSink
	lastUse time.Time
}

type udpAssoc struct {
	c        *carrier.Carrier
	relay    *net.UDPConn
	clientMu sync.Mutex
	client   *net.UDPAddr
	streams  sync.Map
}

func RunUDPAssociate(c *carrier.Carrier) (*net.UDPAddr, func(), error) {
	relay, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		return nil, nil, err
	}
	a := &udpAssoc{c: c, relay: relay}
	go a.pumpFromClient()

	cleanup := func() {
		relay.Close()
		a.streams.Range(func(_, v any) bool {
			s := v.(*udpStream)
			c.Send(frame.Frame{Type: frame.UDPClose, StreamID: s.id})
			c.Unregister(s.id)
			return true
		})
	}
	return relay.LocalAddr().(*net.UDPAddr), cleanup, nil
}

func (a *udpAssoc) pumpFromClient() {
	buf := make([]byte, 65535)
	for {
		n, src, err := a.relay.ReadFromUDP(buf)
		if err != nil {
			return
		}
		host, port, off, err := parseUDPHeader(buf[:n])
		if err != nil {
			continue
		}
		a.clientMu.Lock()
		a.client = src
		a.clientMu.Unlock()
		key := host + ":" + strconv.Itoa(port)
		v, ok := a.streams.Load(key)
		var s *udpStream
		if !ok {
			id := a.c.NextStreamID()
			sink := a.c.Register(id)
			if err := a.c.Send(frame.Frame{Type: frame.OpenUDP, StreamID: id, Payload: frame.EncodeHostPort(host, port)}); err != nil {
				a.c.Unregister(id)
				continue
			}
			select {
			case f := <-sink.Frames:
				if f.Type != frame.OpenAck {
					a.c.Unregister(id)
					continue
				}
			case <-time.After(5 * time.Second):
				a.c.Unregister(id)
				continue
			}
			s = &udpStream{id: id, host: host, port: port, sink: sink, lastUse: time.Now()}
			a.streams.Store(key, s)
			go a.pumpFromUpstream(s)
		} else {
			s = v.(*udpStream)
			s.lastUse = time.Now()
		}
		_ = a.c.Send(frame.Frame{Type: frame.UDPData, StreamID: s.id, Payload: buf[off:n]})
	}
}

func (a *udpAssoc) pumpFromUpstream(s *udpStream) {
	for {
		select {
		case f, ok := <-s.sink.Frames:
			if !ok {
				return
			}
			switch f.Type {
			case frame.UDPData:
				a.clientMu.Lock()
				client := a.client
				a.clientMu.Unlock()
				if client == nil {
					continue
				}
				wrapped := encodeUDPHeader(s.host, s.port, f.Payload)
				_, _ = a.relay.WriteToUDP(wrapped, client)
			case frame.UDPClose:
				return
			}
		case <-s.sink.Closed:
			return
		}
	}
}
