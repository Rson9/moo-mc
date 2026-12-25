package world

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/proto"
)

const (
	OverworldMinY     = -64
	OverworldHeight   = 384
	OverworldSections = OverworldHeight / 16 // 24
	BlocksPerSection  = 4096
	// MC 26.4.1 LevelChunkSection uses PalettedContainerFactory.createForBiomes() -> Strategy$3 (bitsPerAxis=4 -> 4096 entries).
	BiomesPerSection = 4096
)

type ChunkKey struct {
	X, Z int32
}

type Section struct {
	SingleState uint16   // used when Blocks == nil
	Rev         uint32   // increments on any block change in this 16x16x16 section
	Blocks      []uint16 // 4096 entries indexed by (y<<8)|(z<<4)|x (26.4.1 max state ID = 37839 <= 65535)
}

func (s *Section) Get(lx, ly, lz int) int32 {
	if s == nil {
		return 0
	}
	if s.Blocks == nil {
		return int32(s.SingleState)
	}
	return int32(s.Blocks[(ly<<8)|(lz<<4)|lx])
}

func (s *Section) Set(lx, ly, lz int, state int32) {
	st := uint16(state)
	if s.Blocks == nil {
		if s.SingleState == st {
			return
		}
		s.Blocks = make([]uint16, BlocksPerSection)
		if s.SingleState != 0 {
			for i := range s.Blocks {
				s.Blocks[i] = s.SingleState
			}
		}
	} else if s.Blocks[(ly<<8)|(lz<<4)|lx] == st {
		return
	}
	s.Blocks[(ly<<8)|(lz<<4)|lx] = st
	s.Rev++
}

type Chunk struct {
	X, Z     int32
	MinY     int
	Rev      uint32
	Sections []*Section
}

func (c *Chunk) GetBlockState(lx, y, lz int) int32 {
	secIdx := (y - c.MinY) >> 4
	if secIdx < 0 || secIdx >= len(c.Sections) {
		return 0
	}
	return c.Sections[secIdx].Get(lx, (y-c.MinY)&15, lz)
}

func (c *Chunk) SetBlockState(lx, y, lz int, state int32) {
	secIdx := (y - c.MinY) >> 4
	if secIdx < 0 || secIdx >= len(c.Sections) {
		return
	}
	if c.Sections[secIdx] == nil {
		c.Sections[secIdx] = &Section{}
	}
	c.Sections[secIdx].Set(lx, (y-c.MinY)&15, lz, state)
	c.Rev++
}

// ParseLevelChunkWithLight parses S2CPlayLevelChunkWithLight (MC 26.4.1 / 1.21.5+ format).
func ParseLevelChunkWithLight(data []byte, numSections, minY int) (*Chunk, error) {
	r := bytes.NewReader(data)
	var cx, cz pk.Int
	if _, err := cx.ReadFrom(r); err != nil {
		return nil, err
	}
	if _, err := cz.ReadFrom(r); err != nil {
		return nil, err
	}

	// Heightmaps: VarInt count, each entry is HeightmapType(VarInt) + VarInt(longCount) + []uint64
	var hmCount pk.VarInt
	if _, err := hmCount.ReadFrom(r); err != nil {
		return nil, fmt.Errorf("heightmaps count: %w", err)
	}
	for i := 0; i < int(hmCount); i++ {
		var hmType, arrLen pk.VarInt
		if _, err := hmType.ReadFrom(r); err != nil {
			return nil, fmt.Errorf("heightmap[%d] type: %w", i, err)
		}
		if _, err := arrLen.ReadFrom(r); err != nil {
			return nil, fmt.Errorf("heightmap[%d] len: %w", i, err)
		}
		if arrLen < 0 || int64(arrLen)*8 > int64(r.Len()) {
			return nil, fmt.Errorf("heightmap[%d] invalid len %d", i, arrLen)
		}
		if _, err := r.Seek(int64(arrLen)*8, io.SeekCurrent); err != nil {
			return nil, err
		}
	}

	// Chunk section raw byte array
	var secDataLen pk.VarInt
	if _, err := secDataLen.ReadFrom(r); err != nil {
		return nil, fmt.Errorf("section data len: %w", err)
	}
	if secDataLen < 0 || int(secDataLen) > r.Len() {
		return nil, fmt.Errorf("invalid section data len %d (rem %d)", secDataLen, r.Len())
	}
	secBytes := make([]byte, secDataLen)
	if _, err := io.ReadFull(r, secBytes); err != nil {
		return nil, err
	}

	ch := &Chunk{
		X:        int32(cx),
		Z:        int32(cz),
		MinY:     minY,
		Sections: make([]*Section, numSections),
	}

	sr := bytes.NewReader(secBytes)
	for i := 0; i < numSections && sr.Len() > 0; i++ {
		var blockCount int16
		if err := binary.Read(sr, binary.BigEndian, &blockCount); err != nil {
			return ch, fmt.Errorf("section %d blockCount: %w", i, err)
		}
		var fluidCount int16
		if err := binary.Read(sr, binary.BigEndian, &fluidCount); err != nil {
			return ch, fmt.Errorf("section %d fluidCount: %w", i, err)
		}
		// Block states PalettedContainer (4096 entries, indirect threshold 8)
		sec, err := readBlockPalettedContainer(sr)
		if err != nil {
			return ch, fmt.Errorf("section %d blocks: %w", i, err)
		}
		ch.Sections[i] = sec

		// Biomes PalettedContainer (64 entries, indirect threshold 3) — skip cleanly
		if err := skipBiomePalettedContainer(sr); err != nil {
			return ch, fmt.Errorf("section %d biomes: %w", i, err)
		}
	}
	return ch, nil
}

func readBlockPalettedContainer(r *bytes.Reader) (*Section, error) {
	bpe, err := r.ReadByte()
	if err != nil {
		return nil, err
	}
	if bpe == 0 {
		var single pk.VarInt
		if _, err := single.ReadFrom(r); err != nil {
			return nil, err
		}
		return &Section{SingleState: uint16(single)}, nil
	}

	// Strategy$1 (BlockStates):
	//   0     -> ZERO_BITS (SingleValuePalette)
	//   1..4  -> FOUR_BITS_LINEAR (indirect, bitsInMemory = 4)
	//   5..8  -> FIVE..EIGHT_BITS_HASHMAP (indirect, bitsInMemory = bpe)
	//   > 8   -> Configuration$Global (direct, no palette list, bitsInMemory = bpe as written by storage.getBits())
	var palette []uint16
	bits := int(bpe)
	if bpe <= 8 {
		if bits < 4 {
			bits = 4
		}
		var pLen pk.VarInt
		if _, err := pLen.ReadFrom(r); err != nil {
			return nil, err
		}
		if pLen < 0 || pLen > BlocksPerSection {
			return nil, fmt.Errorf("invalid block palette len %d", pLen)
		}
		palette = make([]uint16, pLen)
		for i := range palette {
			var v pk.VarInt
			if _, err := v.ReadFrom(r); err != nil {
				return nil, err
			}
			palette[i] = uint16(v)
		}
	} else {
		// Global/direct palette: server writes storage.getBits() (= globalPaletteBitsInMemory, 16 for 26.4.1 vanilla).
		// Guard against invalid/zero values by falling back to vanilla global bit width.
		if bits > 32 {
			bits = bitWidth(proto.MaxBlockStateID + 1)
		}
	}

	// MC 1.21.5+ / 26.4.1: writeFixedSizeLongArray writes raw uint64 longs with NO VarInt length prefix.
	entriesPerLong := 64 / bits
	numLongs := (BlocksPerSection + entriesPerLong - 1) / entriesPerLong
	mask := uint64((1 << bits) - 1)

	blocks := make([]uint16, BlocksPerSection)
	idx := 0
	for l := 0; l < numLongs; l++ {
		var word uint64
		if err := binary.Read(r, binary.BigEndian, &word); err != nil {
			return nil, err
		}
		for e := 0; e < entriesPerLong && idx < BlocksPerSection; e++ {
			val := uint16((word >> (e * bits)) & mask)
			if palette != nil {
				if int(val) < len(palette) {
					blocks[idx] = palette[val]
				}
			} else {
				blocks[idx] = val
			}
			idx++
		}
	}
	return &Section{Blocks: blocks}, nil
}

func skipBiomePalettedContainer(r *bytes.Reader) error {
	bpe, err := r.ReadByte()
	if err != nil {
		return err
	}
	if bpe == 0 {
		var single pk.VarInt
		_, err := single.ReadFrom(r)
		return err
	}
	// Strategy$3 (Biomes in LevelChunkSection, bitsPerAxis=4 -> 4096 entries):
	//   0     -> ZERO_BITS (SingleValuePalette)
	//   1..8  -> 1..4 Linear, 5..8 HashMap (indirect palette, bits = bpe)
	//   > 8   -> Configuration$Global (direct, no palette list, bits = bpe as written by storage.getBits())
	if bpe <= 8 {
		var pLen pk.VarInt
		if _, err := pLen.ReadFrom(r); err != nil {
			return err
		}
		if pLen < 0 || pLen > BiomesPerSection {
			return fmt.Errorf("invalid biome palette len %d", pLen)
		}
		for i := 0; i < int(pLen); i++ {
			var v pk.VarInt
			if _, err := v.ReadFrom(r); err != nil {
				return err
			}
		}
	}
	bits := int(bpe)
	if bits < 1 || bits > 32 {
		return fmt.Errorf("invalid biome bits per entry %d", bpe)
	}
	entriesPerLong := 64 / bits
	numLongs := (BiomesPerSection + entriesPerLong - 1) / entriesPerLong
	skipBytes := int64(numLongs) * 8
	if skipBytes > int64(r.Len()) {
		return fmt.Errorf("biome data truncated: need %d bytes, have %d (bpe=%d)", skipBytes, r.Len(), bpe)
	}
	_, err = r.Seek(skipBytes, io.SeekCurrent)
	return err
}

func bitWidth(n int) int {
	w := 0
	for (1 << w) < n {
		w++
	}
	if w < 1 {
		return 1
	}
	return w
}

// DecodeBlockPos decodes MC's 64-bit packed BlockPos (x:26 | z:26 | y:12).
func DecodeBlockPos(v int64) (x, y, z int) {
	x = int(v >> 38)
	z = int((v << 26) >> 38)
	y = int((v << 52) >> 52)
	return
}

// EncodeBlockPos encodes (x, y, z) into MC's 64-bit packed BlockPos.
func EncodeBlockPos(x, y, z int) int64 {
	return ((int64(x) & 0x3FFFFFF) << 38) | ((int64(z) & 0x3FFFFFF) << 12) | (int64(y) & 0xFFF)
}
