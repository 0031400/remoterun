package app

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"
)

func printJSON(w io.Writer, v any, stderr io.Writer) int {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		fmt.Fprintf(stderr, "remoterun: encode output: %v\n", err)
		return ExitError
	}
	return ExitOK
}

func formatSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%dB", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	suffix := "KMGTPE"[exp]
	return fmt.Sprintf("%.1f%c", float64(n)/float64(div), suffix)
}

// progress renders a single-line transfer progress on stderr, throttled.
type progressPrinter struct {
	w       io.Writer
	enabled bool
	mu      sync.Mutex
	lastAt  time.Time
	started time.Time
	lastPct int
}

func newProgress(w io.Writer, quiet bool) *progressPrinter {
	return &progressPrinter{w: w, enabled: !quiet, started: time.Now()}
}

func (p *progressPrinter) update(done, total int64) {
	if !p.enabled {
		return
	}
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	if now.Sub(p.lastAt) < 200*time.Millisecond {
		return
	}
	p.lastAt = now
	pct := 0
	if total > 0 {
		pct = int(done * 100 / total)
	}
	elapsed := now.Sub(p.started).Seconds()
	rate := 0.0
	if elapsed > 0 {
		rate = float64(done) / elapsed
	}
	fmt.Fprintf(p.w, "\r  %3d%%  %s / %s  %s/s", pct, formatSize(done), formatSize(total), formatSize(int64(rate)))
	p.lastPct = pct
}

func (p *progressPrinter) done() {
	if !p.enabled {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	fmt.Fprintln(p.w)
}
