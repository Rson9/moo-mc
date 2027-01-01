package mapvec

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

type evt struct {
	kind world.ChunkEvent
	dim  string
	key  world.ChunkKey
	ch   *world.Chunk // non-nil only for ChunkForgotten (already detached from w.Chunks, safe lock-free)
}

type pkey struct {
	dim string
	key world.ChunkKey
}

type pendingEntry struct {
	at      time.Time
	trigger string
}

// Recorder maintains the vector map off the network packet path with strict lock separation
// (w.Mu is NEVER held across Store.Put, disk I/O, or telemetry emission).
type Recorder struct {
	Store   *Store
	events  chan evt
	pending map[pkey]pendingEntry

	Encoded   atomic.Int64
	Changed   atomic.Int64
	EncodeNs  atomic.Int64
	Dropped   atomic.Int64
	Debounce  time.Duration
	PerTick   int
	SaveEvery time.Duration
}

func NewRecorder(s *Store) *Recorder {
	return &Recorder{
		Store:     s,
		events:    make(chan evt, 8192),
		pending:   map[pkey]pendingEntry{},
		Debounce:  12 * time.Second,
		PerTick:   4,
		SaveEvery: 60 * time.Second,
	}
}

// Notify implements world.World.ChunkEvents; always non-blocking.
func (r *Recorder) Notify(kind world.ChunkEvent, dim string, key world.ChunkKey, ch *world.Chunk) {
	if r == nil {
		return
	}
	select {
	case r.events <- evt{kind: kind, dim: dim, key: key, ch: ch}:
	default:
		r.Dropped.Add(1)
	}
}

func (r *Recorder) commitSummary(dim string, sum Summary, trigger string) {
	changed, _, _ := r.Store.Put(dim, sum)
	if !changed {
		return
	}
	r.Changed.Add(1)
	// Map vectors stay in the dedicated navigation map store (map_vectors.bin), never telemetered.
}

func (r *Recorder) Run(ctx context.Context, w *world.World) {
	if r == nil || r.Store == nil || w == nil {
		return
	}
	tick := time.NewTicker(40 * time.Millisecond)
	save := time.NewTicker(r.SaveEvery)
	defer tick.Stop()
	defer save.Stop()
	defer func() { _ = r.Store.Save() }()

	for {
		select {
		case <-ctx.Done():
			return
		case e := <-r.events:
			switch e.kind {
			case world.ChunkForgotten:
				delete(r.pending, pkey{e.dim, e.key})
				if e.ch != nil {
					t0 := time.Now()
					sum := BuildSummary(e.ch, e.dim, DefaultTol, t0.Unix())
					r.Encoded.Add(1)
					r.EncodeNs.Add(time.Since(t0).Nanoseconds())
					r.commitSummary(e.dim, sum, "unload")
				}
			case world.ChunkLoaded:
				k := pkey{e.dim, e.key}
				if _, ok := r.pending[k]; !ok {
					r.pending[k] = pendingEntry{at: time.Now().Add(200 * time.Millisecond), trigger: "load"}
				}
			case world.ChunkChanged:
				k := pkey{e.dim, e.key}
				r.pending[k] = pendingEntry{at: time.Now().Add(r.Debounce), trigger: "changed"}
			}
		case <-tick.C:
			now := time.Now()
			done := 0
			for k, pe := range r.pending {
				if done >= r.PerTick {
					break
				}
				if now.Before(pe.at) {
					continue
				}
				delete(r.pending, k)
				t0 := time.Now()
				w.Mu.RLock()
				ch := w.Chunks[k.key]
				var sum Summary
				has := ch != nil
				if has {
					sum = BuildSummary(ch, k.dim, DefaultTol, t0.Unix())
				}
				w.Mu.RUnlock()
				if has {
					r.Encoded.Add(1)
					r.EncodeNs.Add(time.Since(t0).Nanoseconds())
					r.commitSummary(k.dim, sum, pe.trigger)
				}
				done++
			}
		case <-save.C:
			_ = r.Store.Save()
		}
	}
}
