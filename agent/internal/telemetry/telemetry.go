package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxDailyBytes int64 = 100 * 1024 * 1024 // 100 MiB/day safety cap
	chanBuffer    int   = 1024
)

type logger struct {
	dir     string
	ch      chan []byte
	done    chan struct{}
	closeMu sync.Mutex
	closed  bool
	dropped atomic.Uint64
}

var (
	globalMu sync.RWMutex
	global   *logger
)

// Init starts (or replaces) the process-wide non-blocking JSONL telemetry writer
// storing daily files at <dir>/telemetry_YYYY-MM-DD.jsonl.
func Init(dir string) {
	if dir == "" {
		return
	}
	_ = os.MkdirAll(dir, 0755)
	l := &logger{
		dir:  dir,
		ch:   make(chan []byte, chanBuffer),
		done: make(chan struct{}),
	}
	go l.loop()

	globalMu.Lock()
	old := global
	global = l
	globalMu.Unlock()
	if old != nil {
		old.close()
	}
}

// Close flushes pending records and shuts down the background writer (mainly for tests).
func Close() {
	globalMu.Lock()
	old := global
	global = nil
	globalMu.Unlock()
	if old != nil {
		old.close()
	}
}

// Emit asynchronously records a structured telemetry event. It NEVER blocks the caller.
func Emit(event string, fields map[string]any) {
	globalMu.RLock()
	l := global
	globalMu.RUnlock()
	if l == nil || event == "" {
		return
	}
	now := time.Now()
	rec := make(map[string]any, len(fields)+3)
	rec["ts"] = now.Format(time.RFC3339Nano)
	rec["ts_ms"] = now.UnixMilli()
	rec["event"] = event
	for k, v := range fields {
		rec[k] = v
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	b = append(b, '\n')

	l.closeMu.Lock()
	if l.closed {
		l.closeMu.Unlock()
		return
	}
	select {
	case l.ch <- b:
	default:
		l.dropped.Add(1)
	}
	l.closeMu.Unlock()
}

// TruncateRunes trims s to at most n runes for bounded telemetry fields.
func TruncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func (l *logger) close() {
	l.closeMu.Lock()
	if l.closed {
		l.closeMu.Unlock()
		return
	}
	l.closed = true
	close(l.ch)
	l.closeMu.Unlock()
	<-l.done
}

func (l *logger) loop() {
	defer close(l.done)
	var (
		curDay  string
		curFile *os.File
		curSize int64
	)
	closeCur := func() {
		if curFile != nil {
			_ = curFile.Sync()
			_ = curFile.Close()
			curFile = nil
		}
	}
	defer closeCur()

	syncTicker := time.NewTicker(10 * time.Second)
	defer syncTicker.Stop()
	dirty := false

	for {
		select {
		case line, ok := <-l.ch:
			if !ok {
				return
			}
			day := time.Now().Format("2006-01-02")
			if day != curDay || curFile == nil {
				closeCur()
				curDay = day
				p := filepath.Join(l.dir, "telemetry_"+day+".jsonl")
				f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
				if err != nil {
					continue
				}
				curFile = f
				if st, err := f.Stat(); err == nil {
					curSize = st.Size()
				} else {
					curSize = 0
				}
			}
			if curSize+int64(len(line)) > maxDailyBytes {
				continue
			}
			if n, err := curFile.Write(line); err == nil {
				curSize += int64(n)
				dirty = true
			}
		case <-syncTicker.C:
			if dirty && curFile != nil {
				_ = curFile.Sync()
				dirty = false
			}
		}
	}
}
