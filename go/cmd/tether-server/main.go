package main

import (
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"
)

var (
	frameAddr = flag.String("frame", "0.0.0.0:7777", "frame server listen addr")
	statsAddr = flag.String("stats", "127.0.0.1:9999", "stats http listen addr")
	cap       = flag.Int("cap", 1000, "flow ring buffer capacity")
	statePath = flag.String("state", "/data/local/tmp/tether.state.json", "persistent state file (empty to disable)")
)

func main() {
	flag.Parse()
	rec := NewFlowRecorder(*cap)
	live := NewLive()

	if *statePath != "" {
		if err := loadState(*statePath, rec, live); err != nil {
			log.Printf("load state: %v (continuing)", err)
		} else {
			log.Printf("loaded prior state from %s", *statePath)
		}
		go periodicSave(*statePath, rec, live)
		installSaveOnSignal(*statePath, rec, live)
	}

	go func() {
		log.Printf("stats http on %s", *statsAddr)
		log.Fatal(NewStatsServer(rec, live).Serve(*statsAddr))
	}()

	log.Fatal(NewFrameServer(rec, live).Serve(*frameAddr))
}

func periodicSave(path string, rec *FlowRecorder, live *Live) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for range t.C {
		if err := saveState(path, rec, live); err != nil {
			log.Printf("periodic save: %v", err)
		}
	}
}

func installSaveOnSignal(path string, rec *FlowRecorder, live *Live) {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		s := <-c
		log.Printf("got %v, saving state to %s", s, path)
		if err := saveState(path, rec, live); err != nil {
			log.Printf("save: %v", err)
		}
		os.Exit(0)
	}()
}
