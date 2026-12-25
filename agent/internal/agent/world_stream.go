package agent

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/maprender"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

const (
	worldStreamChunkRadius = 4  // 9x9 chunks (144x144 blocks) around Moo
	worldMaxChunksPerReq   = 24 // cap per HTTP request
)

type worldEntityDTO struct {
	ID   int32   `json:"id"`
	Type string  `json:"t"`
	Name string  `json:"name,omitempty"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	Z    float64 `json:"z"`
	Yaw  float32 `json:"yaw"`
}

type worldStateDTO struct {
	Online   bool              `json:"online"`
	X        float64           `json:"x"`
	Y        float64           `json:"y"`
	Z        float64           `json:"z"`
	Yaw      float32           `json:"yaw"`
	Pitch    float32           `json:"pitch"`
	Dim      string            `json:"dim"`
	DayTime  int64             `json:"dayTime"`
	HP       float32           `json:"hp"`
	Food     int32             `json:"food"`
	Entities []worldEntityDTO  `json:"entities"`
	Chunks   map[string]uint32 `json:"chunks"`
}

type chunkSectionDTO struct {
	SY  int   `json:"sy"`  // section Y index (worldY = sy*16 + ly)
	RLE []int `json:"rle"` // [paletteIdx, count, paletteIdx, count, ...]
}

type chunkPayloadDTO struct {
	CX       int32                   `json:"cx"`
	CZ       int32                   `json:"cz"`
	Rev      uint32                  `json:"rev"`
	MinY     int                     `json:"minY"`
	Palette  []maprender.BlockVisual `json:"palette"`
	Sections []chunkSectionDTO       `json:"sections"`
}

func (a *MooAgent) buildWorldStateDTO() worldStateDTO {
	a.mu.RLock()
	w := a.world
	online := a.online
	a.mu.RUnlock()
	if w == nil {
		return worldStateDTO{Online: false, Dim: "overworld", Chunks: map[string]uint32{}}
	}
	w.Mu.RLock()
	defer w.Mu.RUnlock()

	dto := worldStateDTO{
		Online:   online,
		X:        math.Round(w.X*100) / 100,
		Y:        math.Round(w.Y*100) / 100,
		Z:        math.Round(w.Z*100) / 100,
		Yaw:      float32(math.Round(float64(w.Yaw)*10) / 10),
		Pitch:    float32(math.Round(float64(w.Pitch)*10) / 10),
		Dim:      strings.TrimPrefix(w.Dimension, "minecraft:"),
		DayTime:  w.DayTime,
		HP:       w.Health,
		Food:     w.Food,
		Entities: make([]worldEntityDTO, 0, 16),
		Chunks:   make(map[string]uint32, 81),
	}

	// Collect nearby entities within 64 blocks
	for _, e := range w.Entities {
		if e == nil || e.ID == w.EntityID {
			continue
		}
		dx := e.X - w.X
		dy := e.Y - w.Y
		dz := e.Z - w.Z
		if dx*dx+dy*dy+dz*dz > 64*64 {
			continue
		}
		// Skip tiny item drops / arrows / experience orbs to keep scene clean
		if e.TypeName == "item" || e.TypeName == "experience_orb" || e.TypeName == "arrow" {
			continue
		}
		dto.Entities = append(dto.Entities, worldEntityDTO{
			ID:   e.ID,
			Type: e.TypeName,
			Name: e.PlayerName,
			X:    math.Round(e.X*100) / 100,
			Y:    math.Round(e.Y*100) / 100,
			Z:    math.Round(e.Z*100) / 100,
			Yaw:  float32(math.Round(float64(e.Yaw)*10) / 10),
		})
	}

	// Advertise loaded chunk revisions within radius around Moo
	pcx := int32(math.Floor(w.X)) >> 4
	pcz := int32(math.Floor(w.Z)) >> 4
	for dz := int32(-worldStreamChunkRadius); dz <= worldStreamChunkRadius; dz++ {
		for dx := int32(-worldStreamChunkRadius); dx <= worldStreamChunkRadius; dx++ {
			cx, cz := pcx+dx, pcz+dz
			if ch, ok := w.Chunks[world.ChunkKey{X: cx, Z: cz}]; ok && ch != nil {
				rev := ch.Rev
				if rev == 0 {
					rev = 1
				}
				dto.Chunks[fmt.Sprintf("%d,%d", cx, cz)] = rev
			}
		}
	}

	return dto
}

// handleWorldStream streams lightweight structured pose, entities, and chunk revision
// maps at ~10 Hz over SSE so the browser renders 60 FPS WebGL with near-zero server CPU.
func (a *MooAgent) handleWorldStream(ctx context.Context, rw http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		rw.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	flusher, ok := rw.(http.Flusher)
	if !ok {
		http.Error(rw, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	rw.Header().Set("Content-Type", "text/event-stream")
	rw.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	rw.Header().Set("Connection", "keep-alive")
	rw.Header().Set("X-Accel-Buffering", "no")

	reqCtx := r.Context()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	var lastPayload string
	var lastEmit time.Time

	emit := func(force bool) bool {
		dto := a.buildWorldStateDTO()
		raw, err := json.Marshal(dto)
		if err != nil {
			return true
		}
		s := string(raw)
		if !force && s == lastPayload && time.Since(lastEmit) < 1500*time.Millisecond {
			return true
		}
		lastPayload = s
		lastEmit = time.Now()
		if _, err := fmt.Fprintf(rw, "data: %s\n\n", raw); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	if !emit(true) {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-reqCtx.Done():
			return
		case <-ticker.C:
			if !emit(false) {
				return
			}
		}
	}
}

type rawSectionSnap struct {
	sy          int
	singleState uint16
	blocks      []uint16
}

type rawChunkSnap struct {
	cx, cz   int32
	rev      uint32
	minY     int
	sections []rawSectionSnap
}

// handleWorldChunks returns gzip-compressed, RLE-encoded chunk sections with resolved
// texture-atlas palettes for client-side WebGL mesh construction.
func (a *MooAgent) handleWorldChunks(rw http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		rw.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	keysParam := strings.TrimSpace(r.URL.Query().Get("c"))
	if keysParam == "" {
		http.Error(rw, "missing c param", http.StatusBadRequest)
		return
	}
	parts := strings.Split(keysParam, ";")
	if len(parts) > worldMaxChunksPerReq {
		parts = parts[:worldMaxChunksPerReq]
	}

	a.mu.RLock()
	w := a.world
	a.mu.RUnlock()
	if w == nil {
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write([]byte(`{"chunks":[]}`))
		return
	}

	// Step 1: fast RLock snapshot of requested chunks (raw uint16 slices only)
	snaps := make([]rawChunkSnap, 0, len(parts))
	w.Mu.RLock()
	for _, p := range parts {
		xy := strings.Split(strings.TrimSpace(p), ",")
		if len(xy) != 2 {
			continue
		}
		cx, err1 := strconv.Atoi(xy[0])
		cz, err2 := strconv.Atoi(xy[1])
		if err1 != nil || err2 != nil {
			continue
		}
		ch, ok := w.Chunks[world.ChunkKey{X: int32(cx), Z: int32(cz)}]
		if !ok || ch == nil {
			continue
		}
		rev := ch.Rev
		if rev == 0 {
			rev = 1
		}
		snap := rawChunkSnap{
			cx:   ch.X,
			cz:   ch.Z,
			rev:  rev,
			minY: ch.MinY,
		}
		for i, sec := range ch.Sections {
			if sec == nil {
				continue
			}
			if sec.Blocks == nil && sec.SingleState == 0 {
				continue
			}
			sy := (ch.MinY >> 4) + i
			if sec.Blocks == nil {
				snap.sections = append(snap.sections, rawSectionSnap{
					sy:          sy,
					singleState: sec.SingleState,
				})
			} else {
				cp := make([]uint16, len(sec.Blocks))
				copy(cp, sec.Blocks)
				snap.sections = append(snap.sections, rawSectionSnap{
					sy:     sy,
					blocks: cp,
				})
			}
		}
		snaps = append(snaps, snap)
	}
	w.Mu.RUnlock()

	// Step 2: encode outside lock into compact palette + RLE
	out := make([]chunkPayloadDTO, 0, len(snaps))
	for _, snap := range snaps {
		out = append(out, encodeChunkPayload(snap))
	}

	rw.Header().Set("Content-Type", "application/json")
	rw.Header().Set("Cache-Control", "no-store")

	resp := struct {
		Chunks []chunkPayloadDTO `json:"chunks"`
	}{Chunks: out}

	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		rw.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(rw)
		_ = json.NewEncoder(gz).Encode(resp)
		_ = gz.Close()
		return
	}
	_ = json.NewEncoder(rw).Encode(resp)
}

func encodeChunkPayload(snap rawChunkSnap) chunkPayloadDTO {
	// Palette index 0 is always air / skip.
	palette := []maprender.BlockVisual{{Skip: true, Top: -1, Side: -1, Bottom: -1}}
	stateToPal := map[uint16]int{0: 0}
	visualToPal := map[maprender.BlockVisual]int{}

	resolveState := func(st uint16) int {
		if idx, ok := stateToPal[st]; ok {
			return idx
		}
		name := proto.BlockNameByState(int32(st))
		vis := maprender.ResolveBlockVisual(name)
		if vis.Skip {
			stateToPal[st] = 0
			return 0
		}
		if idx, ok := visualToPal[vis]; ok {
			stateToPal[st] = idx
			return idx
		}
		idx := len(palette)
		palette = append(palette, vis)
		visualToPal[vis] = idx
		stateToPal[st] = idx
		return idx
	}

	sections := make([]chunkSectionDTO, 0, len(snap.sections))
	for _, sec := range snap.sections {
		if sec.blocks == nil {
			palIdx := resolveState(sec.singleState)
			if palIdx == 0 {
				continue
			}
			sections = append(sections, chunkSectionDTO{
				SY:  sec.sy,
				RLE: []int{palIdx, world.BlocksPerSection},
			})
			continue
		}

		// RLE encode 4096 entries; skip section if all entries map to 0 (air/skip)
		rle := make([]int, 0, 256)
		curVal := resolveState(sec.blocks[0])
		curRun := 1
		nonEmpty := curVal != 0
		for i := 1; i < len(sec.blocks); i++ {
			v := resolveState(sec.blocks[i])
			if v != 0 {
				nonEmpty = true
			}
			if v == curVal {
				curRun++
			} else {
				rle = append(rle, curVal, curRun)
				curVal = v
				curRun = 1
			}
		}
		if !nonEmpty {
			continue
		}
		rle = append(rle, curVal, curRun)
		sections = append(sections, chunkSectionDTO{
			SY:  sec.sy,
			RLE: rle,
		})
	}

	return chunkPayloadDTO{
		CX:       snap.cx,
		CZ:       snap.cz,
		Rev:      snap.rev,
		MinY:     snap.minY,
		Palette:  palette,
		Sections: sections,
	}
}
