package mapvec

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

const maxStoredChunks = 20000

type chunkRec struct {
	data   []byte
	digest uint32
	mask   uint16
	feat   [FeatDim]byte
	seen   int64
}

// Store is the persistent, spatially-indexed vector map.
// Each chunk record keeps its 8-dim Feat vector, 16-bit Class mask, and 32-bit surface Digest
// unpacked alongside the compressed quadtree payload (~100-180 B/chunk), so similarity / class /
// flat-site queries filter chunks in O(1) without decoding leaves!
type Store struct {
	mu    sync.RWMutex
	path  string
	dims  map[string]map[uint64]*chunkRec
	dirty bool
}

func ckey(cx, cz int32) uint64 { return uint64(uint32(cx))<<32 | uint64(uint32(cz)) }

func NewStore(path string) *Store {
	s := &Store{path: path, dims: map[string]map[uint64]*chunkRec{}}
	if path != "" {
		_ = s.load()
	}
	return s
}

// Put inserts or updates a chunk's vector summary.
// Returns (changed, prevDigest, encodedBytes) where changed==true iff the chunk is new or its
// surface Digest actually changed (unchanged re-observations only bump Seen in O(1)).
func (s *Store) Put(dim string, sum Summary) (changed bool, prevDigest uint32, encoded []byte) {
	if s == nil {
		return false, 0, nil
	}
	if dim == "" {
		dim = "overworld"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.dims[dim]
	if m == nil {
		m = map[uint64]*chunkRec{}
		s.dims[dim] = m
	}
	k := ckey(sum.CX, sum.CZ)
	if old, ok := m[k]; ok {
		prevDigest = old.digest
		if old.digest == sum.Digest {
			old.seen = sum.Seen
			return false, prevDigest, nil
		}
	}
	enc := Encode(sum)
	m[k] = &chunkRec{
		data:   enc,
		digest: sum.Digest,
		mask:   sum.Mask,
		feat:   sum.Feat,
		seen:   sum.Seen,
	}
	s.dirty = true
	if len(m) > maxStoredChunks {
		s.evictLocked(m)
	}
	return true, prevDigest, enc
}

func (s *Store) evictLocked(m map[uint64]*chunkRec) {
	type kv struct {
		k    uint64
		seen int64
	}
	all := make([]kv, 0, len(m))
	for k, r := range m {
		all = append(all, kv{k, r.seen})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].seen < all[j].seen })
	for _, e := range all[:len(all)/10] {
		delete(m, e.k)
	}
}

func (s *Store) Get(dim string, cx, cz int32) (Summary, bool) {
	if s == nil {
		return Summary{}, false
	}
	s.mu.RLock()
	r := s.dims[dim][ckey(cx, cz)]
	s.mu.RUnlock()
	if r == nil {
		return Summary{}, false
	}
	sum, err := Decode(r.data)
	return sum, err == nil
}

// SurfaceAt queries the remembered surface height and semantic class at world (x, z) in O(1),
// working seamlessly even after the raw voxel chunk has been unloaded by the server.
func (s *Store) SurfaceAt(dim string, x, z int) (h int, class Class, seen int64, ok bool) {
	sum, found := s.Get(dim, int32(x>>4), int32(z>>4))
	if !found {
		return 0, ClassUnknown, 0, false
	}
	l, found := sum.At(x&15, z&15)
	if !found {
		return 0, ClassUnknown, 0, false
	}
	return int(l.H), l.Class, sum.Seen, true
}

// NearestClass locates the closest remembered column matching `class` within maxRadius blocks,
// filtering non-matching chunks in O(1) via their 16-bit class mask without decoding leaves.
func (s *Store) NearestClass(dim string, x, z int, class Class, maxRadius int) (px, pz, h int, ok bool) {
	if s == nil || maxRadius <= 0 {
		return 0, 0, 0, false
	}
	cx0, cz0 := int32(x>>4), int32(z>>4)
	maxR := maxRadius/16 + 1
	best := math.MaxFloat64
	bestFoundRing := -1

	for r := 0; r <= maxR; r++ {
		if bestFoundRing >= 0 && r > bestFoundRing+1 {
			break
		}
		for dz := -r; dz <= r; dz++ {
			for dx := -r; dx <= r; dx++ {
				if max(abs(dx), abs(dz)) != r {
					continue
				}
				var raw []byte
				s.mu.RLock()
				if m := s.dims[dim]; m != nil {
					if rec := m[ckey(cx0+int32(dx), cz0+int32(dz))]; rec != nil && rec.mask&(1<<class) != 0 {
						raw = rec.data
					}
				}
				s.mu.RUnlock()
				if raw == nil {
					continue
				}
				sum, err := Decode(raw)
				if err != nil {
					continue
				}
				for _, l := range sum.Leaves {
					if l.Class != class {
						continue
					}
					bx, bz := int(sum.CX)*16+int(l.X), int(sum.CZ)*16+int(l.Z)
					cxp := clampInt(x, bx, bx+int(l.Size)-1)
					czp := clampInt(z, bz, bz+int(l.Size)-1)
					d := math.Hypot(float64(cxp-x), float64(czp-z))
					if d < best && d <= float64(maxRadius) {
						best, px, pz, h, ok = d, cxp, czp, int(l.H), true
						if bestFoundRing < 0 {
							bestFoundRing = r
						}
					}
				}
			}
		}
	}
	return
}

// NearestFlatSite finds the nearest flat, dry, structure-free chunk suitable for house/farm design
// directly from the 8-dim chunk feature vectors in O(1) per chunk (zero leaf or voxel decoding!).
func (s *Store) NearestFlatSite(dim string, x, z, minDist, maxRadius int) (cx, cy, cz int, ok bool) {
	if s == nil || maxRadius <= 0 {
		return 0, 0, 0, false
	}
	cx0, cz0 := int32(x>>4), int32(z>>4)
	maxR := maxRadius/16 + 1
	bestScore := -1e9

	s.mu.RLock()
	defer s.mu.RUnlock()
	m := s.dims[dim]
	if m == nil {
		return 0, 0, 0, false
	}
	for dz := -maxR; dz <= maxR; dz++ {
		for dx := -maxR; dx <= maxR; dx++ {
			tCX, tCZ := cx0+int32(dx), cz0+int32(dz)
			centerX, centerZ := int(tCX)*16+8, int(tCZ)*16+8
			dist := math.Hypot(float64(centerX-x), float64(centerZ-z))
			if dist < float64(minDist) || dist > float64(maxRadius) {
				continue
			}
			rec := m[ckey(tCX, tCZ)]
			if rec == nil {
				continue
			}
			// Require mostly soil (>=55%), zero lava, <=10% water, zero existing structures, <=3 blocks relief.
			f := rec.feat
			if f[FeatSoil] < 140 || f[FeatLava] > 0 || f[FeatWater] > 26 || f[FeatStructure] > 0 || f[FeatRoughness] > 24 {
				continue
			}
			score := float64(f[FeatSoil]) - float64(f[FeatRoughness])*2.5 - dist*0.8
			if score > bestScore {
				bestScore = score
				cx = centerX
				cy = (int(f[FeatMeanY])*384)/255 - 64
				cz = centerZ
				ok = true
			}
		}
	}
	return
}

// RegionDigest summarizes a multi-chunk neighborhood directly from chunk feature vectors in microseconds.
type RegionDigest struct {
	ChunksKnown int     `json:"chunks_known"`
	SoilPct     int     `json:"soil_pct"`
	WaterPct    int     `json:"water_pct"`
	ForestPct   int     `json:"forest_pct"`
	StructPct   int     `json:"struct_pct"`
	AvgRelief   float64 `json:"avg_relief_blocks"`
}

func (s *Store) SummarizeRegion(dim string, x, z, chunkRadius int) RegionDigest {
	var out RegionDigest
	if s == nil {
		return out
	}
	cx0, cz0 := int32(x>>4), int32(z>>4)
	var soil, water, plant, strc, rough int
	s.mu.RLock()
	if m := s.dims[dim]; m != nil {
		for dz := -chunkRadius; dz <= chunkRadius; dz++ {
			for dx := -chunkRadius; dx <= chunkRadius; dx++ {
				rec := m[ckey(cx0+int32(dx), cz0+int32(dz))]
				if rec == nil {
					continue
				}
				out.ChunksKnown++
				soil += int(rec.feat[FeatSoil])
				water += int(rec.feat[FeatWater])
				plant += int(rec.feat[FeatPlant])
				strc += int(rec.feat[FeatStructure])
				rough += int(rec.feat[FeatRoughness])
			}
		}
	}
	s.mu.RUnlock()
	if n := out.ChunksKnown; n > 0 {
		out.SoilPct = (soil * 100) / (n * 255)
		out.WaterPct = (water * 100) / (n * 255)
		out.ForestPct = (plant * 100) / (n * 255)
		out.StructPct = (strc * 100) / (n * 255)
		out.AvgRelief = math.Round((float64(rough)/float64(n*8))*10) / 10
	}
	return out
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

type Stats struct {
	Dim      string
	Chunks   int
	Bytes    int
	Oldest   int64
	Newest   int64
	AvgBytes float64
}

func (s *Store) Stats() []Stats {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Stats
	for dim, m := range s.dims {
		st := Stats{Dim: dim, Chunks: len(m)}
		for _, r := range m {
			st.Bytes += len(r.data)
			if st.Oldest == 0 || r.seen < st.Oldest {
				st.Oldest = r.seen
			}
			if r.seen > st.Newest {
				st.Newest = r.seen
			}
		}
		if st.Chunks > 0 {
			st.AvgBytes = math.Round(float64(st.Bytes)*10/float64(st.Chunks)) / 10
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Dim < out[j].Dim })
	return out
}

// Totals returns aggregate (chunkCount, payloadBytes) across all dimensions in O(dims).
func (s *Store) Totals() (chunks int, bytes int) {
	if s == nil {
		return 0, 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, m := range s.dims {
		chunks += len(m)
		for _, r := range m {
			bytes += len(r.data)
		}
	}
	return
}

// File format: "MVEC2" | nDims u8 | per dim: nameLen u8, name, count u32, per chunk: len u16, data.
func (s *Store) Save() error {
	if s == nil || s.path == "" {
		return nil
	}
	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return nil
	}
	s.dirty = false
	type dimSnap struct {
		dim   string
		blobs [][]byte
	}
	var snaps []dimSnap
	for dim, m := range s.dims {
		blobs := make([][]byte, 0, len(m))
		for _, r := range m {
			blobs = append(blobs, r.data)
		}
		snaps = append(snaps, dimSnap{dim: dim, blobs: blobs})
	}
	path := s.path
	s.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	_, _ = w.WriteString("MVEC2")
	_ = w.WriteByte(byte(len(snaps)))
	for _, ds := range snaps {
		_ = w.WriteByte(byte(len(ds.dim)))
		_, _ = w.WriteString(ds.dim)
		var n4 [4]byte
		binary.LittleEndian.PutUint32(n4[:], uint32(len(ds.blobs)))
		_, _ = w.Write(n4[:])
		for _, blob := range ds.blobs {
			var n2 [2]byte
			binary.LittleEndian.PutUint16(n2[:], uint16(len(blob)))
			_, _ = w.Write(n2[:])
			_, _ = w.Write(blob)
		}
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *Store) load() error {
	f, err := os.Open(s.path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	magic := make([]byte, 5)
	if _, err := io.ReadFull(r, magic); err != nil || (string(magic) != "MVEC2" && string(magic) != "MVEC1") {
		return errors.New("mapvec: bad magic")
	}
	nd, err := r.ReadByte()
	if err != nil {
		return err
	}
	for i := 0; i < int(nd); i++ {
		nl, err := r.ReadByte()
		if err != nil {
			return err
		}
		name := make([]byte, nl)
		if _, err := io.ReadFull(r, name); err != nil {
			return err
		}
		var n4 [4]byte
		if _, err := io.ReadFull(r, n4[:]); err != nil {
			return err
		}
		cnt := binary.LittleEndian.Uint32(n4[:])
		m := make(map[uint64]*chunkRec, cnt)
		for j := uint32(0); j < cnt; j++ {
			var n2 [2]byte
			if _, err := io.ReadFull(r, n2[:]); err != nil {
				return err
			}
			data := make([]byte, binary.LittleEndian.Uint16(n2[:]))
			if _, err := io.ReadFull(r, data); err != nil {
				return err
			}
			sum, err := Decode(data)
			if err != nil {
				continue
			}
			m[ckey(sum.CX, sum.CZ)] = &chunkRec{
				data:   data,
				digest: sum.Digest,
				mask:   sum.Mask,
				feat:   sum.Feat,
				seen:   sum.Seen,
			}
		}
		s.dims[string(name)] = m
	}
	return nil
}
