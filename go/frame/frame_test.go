package frame

import (
	"bytes"
	"io"
	"testing"
)

func TestRoundTripOpenTCP(t *testing.T) {
	var buf bytes.Buffer
	want := Frame{Type: OpenTCP, StreamID: 42, Payload: EncodeHostPort("example.com", 443)}
	if err := Write(&buf, want); err != nil {
		t.Fatal(err)
	}
	got, err := Read(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != want.Type || got.StreamID != want.StreamID || !bytes.Equal(got.Payload, want.Payload) {
		t.Fatalf("mismatch got=%+v want=%+v", got, want)
	}
	host, port, err := ParseHostPort(got.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if host != "example.com" || port != 443 {
		t.Fatalf("hostport mismatch %s:%d", host, port)
	}
}

func TestTwoFramesBackToBack(t *testing.T) {
	var buf bytes.Buffer
	if err := Write(&buf, Frame{Type: TCPData, StreamID: 1, Payload: []byte{0xAA}}); err != nil {
		t.Fatal(err)
	}
	if err := Write(&buf, Frame{Type: TCPClose, StreamID: 1}); err != nil {
		t.Fatal(err)
	}
	a, err := Read(&buf)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Read(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if a.Type != TCPData || b.Type != TCPClose {
		t.Fatalf("unexpected types: %v %v", a.Type, b.Type)
	}
}

func TestReadEOF(t *testing.T) {
	_, err := Read(bytes.NewReader(nil))
	if err != io.EOF {
		t.Fatalf("expected EOF, got %v", err)
	}
}

func TestZeroLenPayload(t *testing.T) {
	var buf bytes.Buffer
	if err := Write(&buf, Frame{Type: TCPClose, StreamID: 7}); err != nil {
		t.Fatal(err)
	}
	got, err := Read(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Payload) != 0 || got.StreamID != 7 || got.Type != TCPClose {
		t.Fatalf("unexpected: %+v", got)
	}
}

func TestParseHostPortBad(t *testing.T) {
	if _, _, err := ParseHostPort([]byte("nohostorport")); err == nil {
		t.Fatal("expected error")
	}
}
