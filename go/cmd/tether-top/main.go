package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"
)

var (
	curses    = flag.Bool("c", false, "curses TUI mode")
	cursesL   = flag.Bool("curses", false, "curses TUI mode")
	swiftbar  = flag.Bool("s", false, "SwiftBar one-shot output")
	swiftbarL = flag.Bool("swiftbar", false, "SwiftBar one-shot output")
	endpoint  = flag.String("url", "http://127.0.0.1:9999/live", "live stats endpoint")
	topN      = flag.Int("top", 5, "top-N ports per protocol to show")
)

func main() {
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "tether-top: live traffic view of tether-server")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "modes (pick one):")
		fmt.Fprintln(os.Stderr, "  -c, --curses     full-screen TUI, refreshes 1Hz")
		fmt.Fprintln(os.Stderr, "  -s, --swiftbar   one-shot SwiftBar plugin output")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "options:")
		flag.PrintDefaults()
	}
	flag.Parse()
	switch {
	case *curses || *cursesL:
		runCurses()
	case *swiftbar || *swiftbarL:
		runSwiftbar()
	default:
		flag.Usage()
		os.Exit(2)
	}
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

type ErrEntry struct {
	Ts    int64  `json:"ts"`
	Dst   string `json:"dst"`
	Proto string `json:"proto"`
	Error string `json:"error"`
}

type LiveResp struct {
	UpBps        int64                `json:"up_bps"`
	DownBps      int64                `json:"down_bps"`
	WindowSecs   int                  `json:"window_secs"`
	Proto        map[string]LiveProto `json:"proto"`
	ErrorsRecent []ErrEntry           `json:"errors_recent"`
}

func fetch() (LiveResp, error) {
	var r LiveResp
	resp, err := http.Get(*endpoint)
	if err != nil {
		return r, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return r, err
	}
	return r, nil
}

func humanBps(b int64) string {
	f := float64(b)
	units := []string{"B/s", "K/s", "M/s", "G/s"}
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%6.0f %s", f, units[i])
	}
	return fmt.Sprintf("%6.1f %s", f, units[i])
}

const (
	ansiClear     = "\x1b[2J"
	ansiHome      = "\x1b[H"
	ansiCEOL      = "\x1b[K"   // clear to end of LINE
	ansiCEOS      = "\x1b[J"   // clear from cursor to end of SCREEN
	ansiBold      = "\x1b[1m"
	ansiDim       = "\x1b[2m"
	ansiRed       = "\x1b[31m"
	ansiGrn       = "\x1b[32m"
	ansiYel       = "\x1b[33m"
	ansiCyan      = "\x1b[36m"
	ansiReset     = "\x1b[0m"
	ansiHide      = "\x1b[?25l"
	ansiShow      = "\x1b[?25h"
	ansiAltOn     = "\x1b[?1049h"
	ansiAltOff    = "\x1b[?1049l"
)

func runCurses() {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	fmt.Print(ansiAltOn + ansiHide)
	defer fmt.Print(ansiShow + ansiAltOff)

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	render := func() {
		r, err := fetch()
		var sb strings.Builder
		sb.WriteString(ansiClear + ansiHome)
		if err != nil {
			sb.WriteString(ansiRed + "fetch error: " + err.Error() + ansiReset + ansiCEOL + "\n")
			fmt.Print(sb.String())
			return
		}
		sb.WriteString(ansiBold + fmt.Sprintf("tether-top  window=%ds  endpoint=%s", r.WindowSecs, *endpoint) + ansiReset + ansiCEOL + "\n")
		sb.WriteString(fmt.Sprintf("              %s%-12s%s  %s%-12s%s", ansiYel, "up", ansiReset, ansiGrn, "down", ansiReset) + ansiCEOL + "\n")
		sb.WriteString(strings.Repeat("─", 50) + ansiCEOL + "\n")
		sb.WriteString(fmt.Sprintf(" %sTOTAL%s        %s%-12s%s  %s%-12s%s",
			ansiBold, ansiReset,
			ansiYel, humanBps(r.UpBps), ansiReset,
			ansiGrn, humanBps(r.DownBps), ansiReset) + ansiCEOL + "\n")

		protos := []string{}
		for p := range r.Proto {
			protos = append(protos, p)
		}
		sort.Strings(protos)
		for _, p := range protos {
			pp := r.Proto[p]
			sb.WriteString("\n")
			sb.WriteString(fmt.Sprintf(" %s%-5s%s        %s%-12s%s  %s%-12s%s",
				ansiBold, strings.ToUpper(p), ansiReset,
				ansiYel, humanBps(pp.UpBps), ansiReset,
				ansiGrn, humanBps(pp.DownBps), ansiReset) + ansiCEOL + "\n")
			n := *topN
			if n > len(pp.Ports) {
				n = len(pp.Ports)
			}
			for i := 0; i < n; i++ {
				port := pp.Ports[i]
				sb.WriteString(fmt.Sprintf("   %s%5d%s      %s%-12s%s  %s%-12s%s",
					ansiDim, port.Port, ansiReset,
					ansiYel, humanBps(port.UpBps), ansiReset,
					ansiGrn, humanBps(port.DownBps), ansiReset) + ansiCEOL + "\n")
			}
		}

		sb.WriteString("\n" + ansiBold + "ERRORS (most recent)" + ansiReset + ansiCEOL + "\n")
		errs := r.ErrorsRecent
		start := 0
		if len(errs) > 5 {
			start = len(errs) - 5
		}
		for _, e := range errs[start:] {
			ts := time.Unix(e.Ts, 0).Format("15:04:05")
			sb.WriteString(fmt.Sprintf(" %s%s%s %s/%s  %s",
				ansiDim, ts, ansiReset, e.Proto, e.Dst, e.Error) + ansiCEOL + "\n")
		}
		sb.WriteString("\n" + ansiDim + "ctrl-c to exit" + ansiReset + ansiCEOL + "\n")
		// wipe anything left from a taller previous frame
		sb.WriteString(ansiCEOS)
		fmt.Print(sb.String())
	}

	render()
	for {
		select {
		case <-ticker.C:
			render()
		case <-sigs:
			return
		}
	}
}

func runSwiftbar() {
	r, err := fetch()
	if err != nil {
		fmt.Println("⚠")
		fmt.Println("---")
		fmt.Println("tether-server unreachable: " + err.Error())
		return
	}
	// menubar 2-line label (newline = wraps to two lines in SwiftBar)
	fmt.Printf("▲ %s\n", strings.TrimSpace(humanBps(r.UpBps)))
	fmt.Printf("▼ %s\n", strings.TrimSpace(humanBps(r.DownBps)))
	fmt.Println("---")
	fmt.Printf("window: %ds | font=Menlo size=12\n", r.WindowSecs)
	fmt.Printf("up: %s   down: %s | font=Menlo size=12 color=#888\n",
		strings.TrimSpace(humanBps(r.UpBps)), strings.TrimSpace(humanBps(r.DownBps)))
	fmt.Println("---")

	protos := []string{}
	for p := range r.Proto {
		protos = append(protos, p)
	}
	sort.Strings(protos)
	for _, p := range protos {
		pp := r.Proto[p]
		fmt.Printf("%s   ▲ %s   ▼ %s | font=Menlo size=12\n",
			strings.ToUpper(p),
			strings.TrimSpace(humanBps(pp.UpBps)),
			strings.TrimSpace(humanBps(pp.DownBps)))
		n := *topN
		if n > len(pp.Ports) {
			n = len(pp.Ports)
		}
		for i := 0; i < n; i++ {
			port := pp.Ports[i]
			fmt.Printf("--%5d   ▲ %s   ▼ %s | font=Menlo size=12 color=#888\n",
				port.Port,
				strings.TrimSpace(humanBps(port.UpBps)),
				strings.TrimSpace(humanBps(port.DownBps)))
		}
	}

	fmt.Println("---")
	fmt.Println("Recent errors | font=Menlo size=12")
	errs := r.ErrorsRecent
	start := 0
	if len(errs) > 8 {
		start = len(errs) - 8
	}
	if len(errs) == 0 {
		fmt.Println("--(none) | font=Menlo size=12 color=#888")
	}
	for _, e := range errs[start:] {
		ts := time.Unix(e.Ts, 0).Format("15:04:05")
		// SwiftBar separates fields by | — escape pipes in the error
		safeErr := strings.ReplaceAll(e.Error, "|", "/")
		fmt.Printf("--%s  %s/%s  %s | font=Menlo size=12 color=#c00\n", ts, e.Proto, e.Dst, safeErr)
	}
}
