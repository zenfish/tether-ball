package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"time"

	"me.droid/tether/carrier"
)

var (
	listenAddr = flag.String("listen", "127.0.0.1:1080", "SOCKS5 listen addr")
	phoneAddr  = flag.String("phone", "127.0.0.1:7777", "phone frame server (via adb forward)")
)

func main() {
	flag.Parse()

	log.Printf("dialing phone %s", *phoneAddr)
	conn, err := net.DialTimeout("tcp", *phoneAddr, 5*time.Second)
	if err != nil {
		log.Fatalf("dial phone: %v", err)
	}
	c := carrier.New(conn)
	log.Printf("carrier up")

	ln, err := net.Listen("tcp", *listenAddr)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	log.Printf("SOCKS5 listening on %s", *listenAddr)

	// Watchdog: exit non-zero when carrier dies so a supervisor can restart us.
	go func() {
		<-c.Done()
		log.Printf("carrier disconnected, exiting for supervisor restart")
		ln.Close()
		os.Exit(2)
	}()

	for {
		client, err := ln.Accept()
		if err != nil {
			log.Printf("accept: %v", err)
			return
		}
		go serve(client, c)
	}
}

func serve(client net.Conn, c *carrier.Carrier) {
	defer client.Close()

	hdr := make([]byte, 2)
	if _, err := io.ReadFull(client, hdr); err != nil {
		return
	}
	if hdr[0] != 0x05 {
		return
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(client, methods); err != nil {
		return
	}
	client.Write([]byte{0x05, 0x00})

	req := make([]byte, 4)
	if _, err := io.ReadFull(client, req); err != nil {
		return
	}
	if req[0] != 0x05 {
		return
	}
	cmd := req[1]
	atyp := req[3]
	host, port, err := readAddr(client, atyp)
	if err != nil {
		return
	}

	switch cmd {
	case 0x01:
		upstream, err := openTCP(c, host, port)
		if err != nil {
			client.Write(reply(0x05, "0.0.0.0", 0))
			return
		}
		client.Write(reply(0x00, "0.0.0.0", 0))
		go pipe(client, upstream)
		pipe(upstream, client)

	case 0x03:
		bind, cleanup, err := RunUDPAssociate(c)
		if err != nil {
			client.Write(reply(0x01, "0.0.0.0", 0))
			return
		}
		client.Write(reply(0x00, bind.IP.String(), bind.Port))
		io.Copy(io.Discard, client)
		cleanup()

	default:
		client.Write(reply(0x07, "0.0.0.0", 0))
	}
}

func readAddr(r io.Reader, atyp byte) (string, int, error) {
	switch atyp {
	case 0x01:
		buf := make([]byte, 6)
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", 0, err
		}
		return net.IP(buf[:4]).String(), int(binary.BigEndian.Uint16(buf[4:6])), nil
	case 0x03:
		ln := make([]byte, 1)
		if _, err := io.ReadFull(r, ln); err != nil {
			return "", 0, err
		}
		buf := make([]byte, int(ln[0])+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", 0, err
		}
		return string(buf[:ln[0]]), int(binary.BigEndian.Uint16(buf[ln[0]:])), nil
	case 0x04:
		buf := make([]byte, 18)
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", 0, err
		}
		return net.IP(buf[:16]).String(), int(binary.BigEndian.Uint16(buf[16:18])), nil
	}
	return "", 0, fmt.Errorf("bad atyp %d", atyp)
}

func reply(rep byte, bindHost string, bindPort int) []byte {
	ip := net.ParseIP(bindHost).To4()
	if ip == nil {
		ip = net.IPv4(0, 0, 0, 0).To4()
	}
	out := make([]byte, 10)
	out[0] = 0x05
	out[1] = rep
	out[2] = 0x00
	out[3] = 0x01
	copy(out[4:8], ip)
	out[8] = byte(bindPort >> 8)
	out[9] = byte(bindPort)
	return out
}

func pipe(dst io.Writer, src io.Reader) {
	io.Copy(dst, src)
	if c, ok := dst.(io.Closer); ok {
		c.Close()
	}
	_ = strconv.Itoa(0)
}
