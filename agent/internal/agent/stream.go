package agent

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/maprender"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// streamHub runs at most ONE shared render goroutine per active camera mode ("pov" / "iso")
// and broadcasts JPEG frames to all connected MJPEG viewers.
// With 0 viewers, CPU usage is strictly 0%.
type streamHub struct {
	mu      sync.Mutex
	subs    map[string]map[chan []byte]struct{}
	running map[string]bool
	latest  map[string][]byte
}

func newStreamHub() *streamHub {
	return &streamHub{
		subs:    map[string]map[chan []byte]struct{}{},
		running: map[string]bool{},
		latest:  map[string][]byte{},
	}
}

func (h *streamHub) subscribe(ctx context.Context, mode string, getWorld func() *world.World) (chan []byte, func()) {
	ch := make(chan []byte, 2)
	h.mu.Lock()
	if h.subs[mode] == nil {
		h.subs[mode] = map[chan []byte]struct{}{}
	}
	h.subs[mode][ch] = struct{}{}
	if prev := h.latest[mode]; len(prev) > 0 {
		ch <- prev
	}
	if !h.running[mode] {
		h.running[mode] = true
		go h.runBroadcaster(ctx, mode, getWorld)
	}
	h.mu.Unlock()

	unsub := func() {
		h.mu.Lock()
		if m := h.subs[mode]; m != nil {
			delete(m, ch)
		}
		h.mu.Unlock()
	}
	return ch, unsub
}

func (h *streamHub) runBroadcaster(ctx context.Context, mode string, getWorld func() *world.World) {
	// Target ~8 FPS for POV and ~4 FPS for Iso: smooth live video with very low CPU budget.
	interval := 125 * time.Millisecond
	if mode == "iso" {
		interval = 250 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var lastKey string
	var lastFrame []byte
	var lastEmit time.Time

	for {
		select {
		case <-ctx.Done():
			h.mu.Lock()
			h.running[mode] = false
			h.mu.Unlock()
			return
		case <-ticker.C:
		}

		h.mu.Lock()
		nSubs := len(h.subs[mode])
		if nSubs == 0 {
			h.running[mode] = false
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()

		w := getWorld()
		if w == nil {
			continue
		}

		// Skip re-rendering if camera pose & world time are unchanged within 1s (0% idle CPU).
		w.Mu.RLock()
		poseKey := fmt.Sprintf("%.2f,%.2f,%.2f,%.1f,%.1f,%s,%d", w.X, w.Y, w.Z, w.Yaw, w.Pitch, w.Dimension, w.DayTime/40)
		w.Mu.RUnlock()

		var frame []byte
		if poseKey == lastKey && len(lastFrame) > 0 {
			if time.Since(lastEmit) < 1200*time.Millisecond {
				continue
			}
			frame = lastFrame
		} else {
			var err error
			if mode == "iso" {
				frame, err = maprender.RenderIsoJPEG(w)
			} else {
				frame, err = maprender.RenderPOVJPEG(w)
			}
			if err != nil || len(frame) == 0 {
				continue
			}
			lastKey = poseKey
			lastFrame = frame
		}
		lastEmit = time.Now()

		h.mu.Lock()
		h.latest[mode] = frame
		for ch := range h.subs[mode] {
			select {
			case ch <- frame:
			default:
				// Slow client: drop older queued frame and push freshest one.
				select {
				case <-ch:
				default:
				}
				select {
				case ch <- frame:
				default:
				}
			}
		}
		h.mu.Unlock()
	}
}

func (a *MooAgent) handleMJPEGStream(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	if mode != "iso" {
		mode = "pov"
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=mooframe")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := a.streams.subscribe(ctx, mode, func() *world.World {
		a.mu.RLock()
		defer a.mu.RUnlock()
		return a.world
	})
	defer unsub()

	reqCtx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-reqCtx.Done():
			return
		case frame := <-ch:
			if len(frame) == 0 {
				continue
			}
			header := fmt.Sprintf("--mooframe\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(frame))
			if _, err := w.Write([]byte(header)); err != nil {
				return
			}
			if _, err := w.Write(frame); err != nil {
				return
			}
			if _, err := w.Write([]byte("\r\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
