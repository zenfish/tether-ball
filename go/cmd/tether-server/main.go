package main

import (
	"flag"
	"log"
)

var (
	frameAddr = flag.String("frame", "0.0.0.0:7777", "frame server listen addr")
	statsAddr = flag.String("stats", "127.0.0.1:9999", "stats http listen addr")
	cap       = flag.Int("cap", 1000, "flow ring buffer capacity")
)

func main() {
	flag.Parse()
	rec := NewFlowRecorder(*cap)
	live := NewLive()

	go func() {
		log.Printf("stats http on %s", *statsAddr)
		log.Fatal(NewStatsServer(rec, live).Serve(*statsAddr))
	}()

	log.Fatal(NewFrameServer(rec, live).Serve(*frameAddr))
}
