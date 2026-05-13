package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// bpsCells maps bps → 0..10 cells on a log10-decade scale.
//   0   → 0 cells
//   1 B → 1 cell
//   1 K → 4 cells
//   1 M → 7 cells
//   1 G → 10 cells
func bpsCells(bps int64) int {
	if bps <= 0 {
		return 0
	}
	c := int(math.Floor(math.Log10(float64(bps)))) + 1
	if c < 0 {
		return 0
	}
	if c > 10 {
		return 10
	}
	return c
}

// bar renders a 10-cell VU bar with a peak-hold marker.
//   ▮ filled cell (current)
//   ▯ empty cell
//   ❙ peak marker (only when peak cells > current cells)
func bar(curBps, peakBps int64) string {
	cur := bpsCells(curBps)
	peak := bpsCells(peakBps)
	cells := make([]rune, 10)
	for i := 0; i < 10; i++ {
		if i < cur {
			cells[i] = '▮'
		} else {
			cells[i] = '▯'
		}
	}
	if peak > cur && peak >= 1 && peak <= 10 {
		cells[peak-1] = '❙'
	}
	return string(cells)
}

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
	Port        int   `json:"port"`
	UpBps       int64 `json:"up_bps"`
	DownBps     int64 `json:"down_bps"`
	PeakUpBps   int64 `json:"peak_up_bps"`
	PeakDownBps int64 `json:"peak_down_bps"`
}

type LiveProto struct {
	UpBps       int64      `json:"up_bps"`
	DownBps     int64      `json:"down_bps"`
	PeakUpBps   int64      `json:"peak_up_bps"`
	PeakDownBps int64      `json:"peak_down_bps"`
	Ports       []LivePort `json:"ports"`
}

type ErrEntry struct {
	Ts    int64  `json:"ts"`
	Dst   string `json:"dst"`
	Proto string `json:"proto"`
	Error string `json:"error"`
}

type TopFlow struct {
	Dst       string `json:"dst"`
	Proto     string `json:"proto"`
	BytesUp   int64  `json:"bytes_up"`
	BytesDown int64  `json:"bytes_down"`
}

type LiveResp struct {
	UpBps        int64                `json:"up_bps"`
	DownBps      int64                `json:"down_bps"`
	PeakUpBps    int64                `json:"peak_up_bps"`
	PeakDownBps  int64                `json:"peak_down_bps"`
	WindowSecs   int                  `json:"window_secs"`
	Proto        map[string]LiveProto `json:"proto"`
	SparkUp      []int64              `json:"spark_up"`
	SparkDown    []int64              `json:"spark_down"`
	TopFlows     []TopFlow            `json:"top_flows"`
	ErrorsRecent []ErrEntry           `json:"errors_recent"`
}

// sparkline renders per-second bps values as a string of block characters.
// Auto-scales: max of window maps to █, zero to space.
func sparkline(vals []int64) string {
	if len(vals) == 0 {
		return ""
	}
	chars := []rune{' ', '▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}
	var max int64
	for _, v := range vals {
		if v > max {
			max = v
		}
	}
	if max == 0 {
		return strings.Repeat(" ", len(vals))
	}
	var sb strings.Builder
	for _, v := range vals {
		idx := int(float64(v) / float64(max) * 8.0)
		if idx < 0 {
			idx = 0
		}
		if idx > 8 {
			idx = 8
		}
		sb.WriteRune(chars[idx])
	}
	return sb.String()
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func humanBytes(b int64) string {
	f := float64(b)
	units := []string{"B", "K", "M", "G"}
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f %s", f, units[i])
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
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
	ansiClear  = "\x1b[2J"
	ansiHome   = "\x1b[H"
	ansiCEOL   = "\x1b[K" // clear to end of LINE
	ansiCEOS   = "\x1b[J" // clear from cursor to end of SCREEN
	ansiBold   = "\x1b[1m"
	ansiDim    = "\x1b[2m"
	ansiRed    = "\x1b[31m"
	ansiCyan   = "\x1b[36m"
	ansiBriRed = "\x1b[91m" // bright red — for "up"
	ansiBriBlu = "\x1b[94m" // bright blue — for "down"
	ansiReset  = "\x1b[0m"
	ansiHide   = "\x1b[?25l"
	ansiShow   = "\x1b[?25h"
	ansiAltOn  = "\x1b[?1049h"
	ansiAltOff = "\x1b[?1049l"
)

type winsize struct {
	rows, cols, xpix, ypix uint16
}

func termSize() (rows, cols int) {
	ws := winsize{}
	_, _, errno := syscall.Syscall(
		syscall.SYS_IOCTL,
		os.Stdout.Fd(),
		uintptr(syscall.TIOCGWINSZ),
		uintptr(unsafe.Pointer(&ws)),
	)
	if errno != 0 || ws.rows == 0 {
		return 24, 80
	}
	return int(ws.rows), int(ws.cols)
}

func runCurses() {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	fmt.Print(ansiAltOn + ansiHide)
	defer fmt.Print(ansiShow + ansiAltOff)

	var rowsAt atomic.Int64
	var colsAt atomic.Int64
	r, c := termSize()
	rowsAt.Store(int64(r))
	colsAt.Store(int64(c))

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	const errLines = 5
	render := func() {
		r, err := fetch()
		rows := int(rowsAt.Load())
		var sb strings.Builder
		sb.WriteString(ansiClear + ansiHome)
		if err != nil {
			sb.WriteString(ansiRed + "fetch error: " + err.Error() + ansiReset + ansiCEOL + "\n")
			fmt.Print(sb.String())
			return
		}

		// Top section: title, header, totals, per-proto breakdown.
		sb.WriteString(fmt.Sprintf("%snetwork traffic %sin%s/%sout%s  ·  %srefresh %ds  ·  peak (❙) = 60s max  ·  top flows = 15m  ·  data-from=%s%s",
			ansiBold, ansiBriRed, ansiReset+ansiBold, ansiBriBlu, ansiReset+ansiBold,
			ansiReset+ansiDim, r.WindowSecs, *endpoint, ansiReset) + ansiCEOL + "\n")
		// header row aligns with data rows below: 14 col label + bps + bar
		sb.WriteString(fmt.Sprintf("              %sin%s          %sout%s",
			ansiBriRed, ansiReset, ansiBriBlu, ansiReset) + ansiCEOL + "\n")
		sb.WriteString(strings.Repeat("─", 70) + ansiCEOL + "\n")
		sb.WriteString(fmt.Sprintf(" %sTOTAL%s        %s%-9s %s%s   %s%-9s %s%s",
			ansiBold, ansiReset,
			ansiBriRed, humanBps(r.UpBps), bar(r.UpBps, r.PeakUpBps), ansiReset,
			ansiBriBlu, humanBps(r.DownBps), bar(r.DownBps, r.PeakDownBps), ansiReset) + ansiCEOL + "\n")
		// blank line between TOTAL VU bars and 60s sparklines
		sb.WriteString(ansiCEOL + "\n")
		if len(r.SparkUp) > 0 || len(r.SparkDown) > 0 {
			sb.WriteString(fmt.Sprintf("              %s%-9s%s %s%s%s",
				ansiDim, "60s in", ansiReset, ansiBriRed, sparkline(r.SparkUp), ansiReset) + ansiCEOL + "\n")
			sb.WriteString(fmt.Sprintf("              %s%-9s%s %s%s%s",
				ansiDim, "60s out", ansiReset, ansiBriBlu, sparkline(r.SparkDown), ansiReset) + ansiCEOL + "\n")
		}

		protos := []string{}
		for p := range r.Proto {
			protos = append(protos, p)
		}
		sort.Strings(protos)
		for _, p := range protos {
			pp := r.Proto[p]
			sb.WriteString("\n")
			sb.WriteString(fmt.Sprintf(" %s%-5s%s        %s%-9s %s%s   %s%-9s %s%s",
				ansiBold, strings.ToUpper(p), ansiReset,
				ansiBriRed, humanBps(pp.UpBps), bar(pp.UpBps, pp.PeakUpBps), ansiReset,
				ansiBriBlu, humanBps(pp.DownBps), bar(pp.DownBps, pp.PeakDownBps), ansiReset) + ansiCEOL + "\n")
			n := *topN
			if n > len(pp.Ports) {
				n = len(pp.Ports)
			}
			for i := 0; i < n; i++ {
				port := pp.Ports[i]
				sb.WriteString(fmt.Sprintf("   %s%5d%s      %s%-9s %s%s   %s%-9s %s%s",
					ansiDim, port.Port, ansiReset,
					ansiBriRed, humanBps(port.UpBps), bar(port.UpBps, port.PeakUpBps), ansiReset,
					ansiBriBlu, humanBps(port.DownBps), bar(port.DownBps, port.PeakDownBps), ansiReset) + ansiCEOL + "\n")
			}
		}

		// Top flows section (recent flows by bytes).
		if len(r.TopFlows) > 0 {
			sb.WriteString("\n" + ansiBold + " TOP FLOWS" + ansiReset + ansiDim + " — last 15m" + ansiReset + ansiCEOL + "\n")
			for i, tf := range r.TopFlows {
				if i >= 5 {
					break
				}
				sb.WriteString(fmt.Sprintf("   %s%-5s%s  %-40s  %s↑%s %-8s  %s↓%s %-8s",
					ansiDim, tf.Proto, ansiReset,
					trunc(tf.Dst, 40),
					ansiBriRed, ansiReset, humanBytes(tf.BytesUp),
					ansiBriBlu, ansiReset, humanBytes(tf.BytesDown)) + ansiCEOL + "\n")
			}
		}

		// Pin ERRORS + ctrl-c to bottom of terminal.
		// Layout from bottom up:
		//   row rows     : "ctrl-c to exit"
		//   row rows-1   : (blank)
		//   rows rows-2..rows-1-errLines : error rows
		//   row rows-2-errLines : "ERRORS" header
		errHeaderRow := rows - 2 - errLines
		if errHeaderRow < 1 {
			errHeaderRow = 1
		}
		// Move to header row, draw header.
		sb.WriteString(fmt.Sprintf("\x1b[%d;1H%sERRORS (most recent)%s%s",
			errHeaderRow, ansiBold, ansiReset, ansiCEOL))
		errs := r.ErrorsRecent
		start := 0
		if len(errs) > errLines {
			start = len(errs) - errLines
		}
		shown := errs[start:]
		for i := 0; i < errLines; i++ {
			sb.WriteString(fmt.Sprintf("\x1b[%d;1H%s", errHeaderRow+1+i, ansiCEOL))
			if i < len(shown) {
				e := shown[i]
				ts := time.Unix(e.Ts, 0).Format("15:04:05")
				sb.WriteString(fmt.Sprintf(" %s%s%s %s/%s  %s",
					ansiDim, ts, ansiReset, e.Proto, e.Dst, e.Error))
			}
		}
		// ctrl-c on bottom row.
		sb.WriteString(fmt.Sprintf("\x1b[%d;1H%s%sctrl-c to exit%s%s",
			rows, ansiCEOL, ansiDim, ansiReset, ansiCEOL))

		fmt.Print(sb.String())
	}

	render()
	for {
		select {
		case <-ticker.C:
			render()
		case <-winch:
			r, c := termSize()
			rowsAt.Store(int64(r))
			colsAt.Store(int64(c))
			render()
		case <-sigs:
			return
		}
	}
}

// Plain SwiftBar (no ANSI). Each row splits into one red "▲ up" line and
// one blue "▼ down" line — bright link-style colors so the bars stand out.
const (
	colorUp   = "#ff3030" // bright red
	colorDown = "#007aff" // macOS link blue
	colorDim  = "#888888"
	colorErr  = "#c00000"
)

// barColumn = column where the VU bar starts in the dropdown rows.
// Format per row is: <indent><arrow><space><value padded to bpsWidth><space><bar>
// Pick widest indent (4 for ports) + 2 (arrow+space) + bpsWidth + 1 (space).
const (
	bpsWidth = 9 // "999.9 K/s"
	indentPort  = "    "
	indentProto = "  "
	indentTotal = "  "
)

func upLine(b, peak int64, font string, size int, indent string) string {
	left := fmt.Sprintf("%s▲ %-*s", indent, bpsWidth, strings.TrimSpace(humanBps(b)))
	return fmt.Sprintf("%-16s %s | color=%s font=%s size=%d",
		left, bar(b, peak), colorUp, font, size)
}
func downLine(b, peak int64, font string, size int, indent string) string {
	left := fmt.Sprintf("%s▼ %-*s", indent, bpsWidth, strings.TrimSpace(humanBps(b)))
	return fmt.Sprintf("%-16s %s | color=%s font=%s size=%d",
		left, bar(b, peak), colorDown, font, size)
}

func runSwiftbar() {
	r, err := fetch()
	if err != nil {
		fmt.Println("⚠")
		fmt.Println("---")
		fmt.Println("tether-server unreachable: " + err.Error())
		return
	}

	// Menubar label: 2 stacked lines, colored, with VU bars + peak hold.
	fmt.Printf("▲ %-8s %s | color=%s font=Menlo size=10\n",
		strings.TrimSpace(humanBps(r.UpBps)), bar(r.UpBps, r.PeakUpBps), colorUp)
	fmt.Printf("▼ %-8s %s | color=%s font=Menlo size=10\n",
		strings.TrimSpace(humanBps(r.DownBps)), bar(r.DownBps, r.PeakDownBps), colorDown)

	fmt.Println("---")
	fmt.Printf("window: %ds | color=%s font=Menlo size=11\n", r.WindowSecs, colorDim)
	if len(r.SparkUp) > 0 {
		fmt.Printf("60s ▲ %s | color=%s font=Menlo size=11\n", sparkline(r.SparkUp), colorUp)
		fmt.Printf("60s ▼ %s | color=%s font=Menlo size=11\n", sparkline(r.SparkDown), colorDown)
	}
	fmt.Printf("TOTAL\n")
	fmt.Println(upLine(r.UpBps, r.PeakUpBps, "Menlo", 13, indentTotal))
	fmt.Println(downLine(r.DownBps, r.PeakDownBps, "Menlo", 13, indentTotal))

	protos := []string{}
	for p := range r.Proto {
		protos = append(protos, p)
	}
	sort.Strings(protos)
	for _, p := range protos {
		pp := r.Proto[p]
		fmt.Printf("%s\n", strings.ToUpper(p))
		fmt.Println(upLine(pp.UpBps, pp.PeakUpBps, "Menlo", 13, indentProto))
		fmt.Println(downLine(pp.DownBps, pp.PeakDownBps, "Menlo", 13, indentProto))
		n := *topN
		if n > len(pp.Ports) {
			n = len(pp.Ports)
		}
		for i := 0; i < n; i++ {
			port := pp.Ports[i]
			fmt.Printf("  %d | color=%s font=Menlo size=11\n", port.Port, colorDim)
			fmt.Println(upLine(port.UpBps, port.PeakUpBps, "Menlo", 11, indentPort))
			fmt.Println(downLine(port.DownBps, port.PeakDownBps, "Menlo", 11, indentPort))
		}
	}

	if len(r.TopFlows) > 0 {
		fmt.Println("---")
		fmt.Println("TOP FLOWS — last 15m | font=Menlo size=12")
		for i, tf := range r.TopFlows {
			if i >= 8 {
				break
			}
			fmt.Printf("%-5s %-32s  ↑ %-8s  ↓ %-8s | color=%s font=Menlo size=11\n",
				tf.Proto, trunc(tf.Dst, 32),
				humanBytes(tf.BytesUp), humanBytes(tf.BytesDown),
				colorDim)
		}
	}

	fmt.Println("---")
	fmt.Println("ERRORS (recent) | font=Menlo size=12")
	errs := r.ErrorsRecent
	start := 0
	if len(errs) > 8 {
		start = len(errs) - 8
	}
	if len(errs) == 0 {
		fmt.Printf("(none) | color=%s font=Menlo size=11\n", colorDim)
	}
	for _, e := range errs[start:] {
		ts := time.Unix(e.Ts, 0).Format("15:04:05")
		safeErr := strings.ReplaceAll(e.Error, "|", "/")
		fmt.Printf("%s  %s/%s  %s | color=%s font=Menlo size=11\n",
			ts, e.Proto, e.Dst, safeErr, colorErr)
	}
}
