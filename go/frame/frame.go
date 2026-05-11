package frame

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"strconv"
)

type Type byte

const (
	OpenTCP  Type = 0x01
	TCPData  Type = 0x02
	TCPClose Type = 0x03
	OpenUDP  Type = 0x04
	UDPData  Type = 0x05
	UDPClose Type = 0x06
	OpenAck  Type = 0x07
	OpenErr  Type = 0x08
)

type Frame struct {
	Type     Type
	StreamID uint32
	Payload  []byte
}

func Write(w io.Writer, f Frame) error {
	if len(f.Payload) > 0xFFFF {
		return fmt.Errorf("payload too large: %d", len(f.Payload))
	}
	hdr := make([]byte, 7)
	hdr[0] = byte(f.Type)
	binary.BigEndian.PutUint32(hdr[1:5], f.StreamID)
	binary.BigEndian.PutUint16(hdr[5:7], uint16(len(f.Payload)))
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	if len(f.Payload) > 0 {
		if _, err := w.Write(f.Payload); err != nil {
			return err
		}
	}
	return nil
}

func Read(r io.Reader) (Frame, error) {
	hdr := make([]byte, 7)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return Frame{}, err
	}
	n := binary.BigEndian.Uint16(hdr[5:7])
	payload := make([]byte, n)
	if n > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return Frame{}, err
		}
	}
	return Frame{
		Type:     Type(hdr[0]),
		StreamID: binary.BigEndian.Uint32(hdr[1:5]),
		Payload:  payload,
	}, nil
}

func EncodeHostPort(host string, port int) []byte {
	out := make([]byte, 0, len(host)+1+5)
	out = append(out, host...)
	out = append(out, 0)
	out = append(out, strconv.Itoa(port)...)
	return out
}

func ParseHostPort(p []byte) (string, int, error) {
	i := bytes.IndexByte(p, 0)
	if i <= 0 || i >= len(p)-1 {
		return "", 0, fmt.Errorf("bad host\\0port payload")
	}
	port, err := strconv.Atoi(string(p[i+1:]))
	if err != nil {
		return "", 0, err
	}
	return string(p[:i]), port, nil
}
