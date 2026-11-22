package transport

import (
	"io"
	"sync"
	"time"
)

// stderrWriter bounds untrusted remote diagnostics without retaining long lines.
// One instance spans a Connect's probe, upload and long-lived coordinator.
type stderrWriter struct {
	mu     sync.Mutex
	dst    io.Writer
	line   []byte
	window time.Time
	lines  int
}

func (w *stderrWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, b := range p {
		if b != '\n' {
			if len(w.line) < 512 {
				w.line = append(w.line, b)
			}
			continue
		}
		now := time.Now()
		if w.window.IsZero() || now.Sub(w.window) >= time.Minute {
			w.window = now
			w.lines = 0
		}
		if w.lines < 20 {
			w.lines++
			if _, e := w.dst.Write(append(w.line, '\n')); e != nil {
				w.line = w.line[:0]
				return 0, e
			}
		}
		w.line = w.line[:0]
	}
	return len(p), nil
}
