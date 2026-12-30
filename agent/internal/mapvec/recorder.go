package mapvec

import (
	"context"
	"math"
	"sync/atomic"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/telemetry"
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

func (r *Recorder) commitSummary(dim string, sum Summary, trigger string, nearPlayer bool) {
	changed, prevDigest, enc := r.Store.Put(dim, sum)
	if !changed {
		return
	}
	r.Changed.Add(1)
	// Log spatio-temporal vector delta into telemetry.db whenever a chunk changed via block edit
	// or sits within the player's active 5-chunk radius (captures base builds, farm tilling,
	// creeper craters, and nearby terrain evolution without flooding distant horizon loads).
	if nearPlayer || prevDigest != 0 || trigger == "changed" {
		telemetry.Emit("chunk_vector", map[string]any{
			"dim":         dim,
			"cx":          int(sum.CX),
			"cz":          int(sum.CZ),
			"digest":      int64(sum.Digest),
			"prev_digest": int64(prevDigest),
			"trigger":     trigger,
			"leaves":      len(sum.Leaves),
			"max_err":     int(sum.MaxErr),
			"class_mask":  int(sum.Mask),
			"feat_vec":    append([]byte(nil), sum.Feat[:]...),
			"vec_blob":    append([]byte(nil), enc...),
		})
	}
}

func isNearPlayer(w *world.World, cx, cz int32) bool {
	if w == nil {
		return false
	}
	px, _, pz := w.Pos()
	pcx, pcz := int32(int(math.Floor(px))>>4), int32(int(math.Floor(pz))>>4)
	dx, dz := cx-pcx, cz-pcz
	return dx >= -5 && dx <= 5 && dz >= -5 && dz <= 5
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
					r.commitSummary(e.dim, sum, "unload", isNearPlayer(w, e.key.X, e.key.Z))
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
					r.commitSummary(k.dim, sum, pe.trigger, isNearPlayer(w, k.key.X, k.key.Z))
				}
				done++
			}
		case <-save.C:
			_ = r.Store.Save()
		}
	}
}
