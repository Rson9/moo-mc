package world

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/google/uuid"
	"github.com/minorcell/moo-mc/agent/internal/proto"
)

func encodePaletted(buf *bytes.Buffer, bpe byte, palette []int32, entries int, values []int32) {
	buf.WriteByte(bpe)
	if bpe == 0 {
		_, _ = pk.VarInt(palette[0]).WriteTo(buf)
		return
	}
	if palette != nil {
		_, _ = pk.VarInt(len(palette)).WriteTo(buf)
		for _, v := range palette {
			_, _ = pk.VarInt(v).WriteTo(buf)
		}
	}
	bits := int(bpe)
	epl := 64 / bits
	numLongs := (entries + epl - 1) / epl
	mask := uint64((1 << bits) - 1)
	idx := 0
	for l := 0; l < numLongs; l++ {
		var word uint64
		for e := 0; e < epl && idx < entries; e++ {
			var v uint64
			if idx < len(values) {
				v = uint64(values[idx]) & mask
			}
			word |= v << (e * bits)
			idx++
		}
		_ = binary.Write(buf, binary.BigEndian, word)
	}
}

func TestParseLevelChunkWithLight_26_4_1(t *testing.T) {
	var secBuf bytes.Buffer
	// Section 0: single block (state 1), single biome (biome 1)
	_ = binary.Write(&secBuf, binary.BigEndian, int16(4096))
	_ = binary.Write(&secBuf, binary.BigEndian, int16(0))
	encodePaletted(&secBuf, 0, []int32{1}, BlocksPerSection, nil)
	encodePaletted(&secBuf, 0, []int32{1}, BiomesPerSection, nil)

	// Section 1: 4-bit indirect block, 2-bit indirect biome (4096 entries!)
	_ = binary.Write(&secBuf, binary.BigEndian, int16(100))
	_ = binary.Write(&secBuf, binary.BigEndian, int16(0))
	blockVals := make([]int32, BlocksPerSection)
	blockVals[(3<<8)|(2<<4)|1] = 1 // lx=1, ly=3, lz=2 -> palette[1] = 42
	encodePaletted(&secBuf, 4, []int32{0, 42}, BlocksPerSection, blockVals)
	biomeVals := make([]int32, BiomesPerSection)
	biomeVals[0] = 1
	biomeVals[4095] = 2
	encodePaletted(&secBuf, 2, []int32{1, 2, 3}, BiomesPerSection, biomeVals)

	// Section 2: 16-bit direct block, 5-bit indirect biome (4096 entries, tests bpe > 3 and <= 8!)
	_ = binary.Write(&secBuf, binary.BigEndian, int16(50))
	_ = binary.Write(&secBuf, binary.BigEndian, int16(5))
	directVals := make([]int32, BlocksPerSection)
	directVals[(0<<8)|(0<<4)|0] = 12345
	encodePaletted(&secBuf, 16, nil, BlocksPerSection, directVals)
	biomePal := make([]int32, 20)
	for i := range biomePal {
		biomePal[i] = int32(i)
	}
	encodePaletted(&secBuf, 5, biomePal, BiomesPerSection, make([]int32, BiomesPerSection))

	var pkt bytes.Buffer
	_, _ = pk.Int(7).WriteTo(&pkt)  // cx
	_, _ = pk.Int(-3).WriteTo(&pkt) // cz
	_, _ = pk.VarInt(0).WriteTo(&pkt) // 0 heightmaps
	_, _ = pk.VarInt(secBuf.Len()).WriteTo(&pkt)
	pkt.Write(secBuf.Bytes())

	ch, err := ParseLevelChunkWithLight(pkt.Bytes(), 3, -64)
	if err != nil {
		t.Fatalf("ParseLevelChunkWithLight failed: %v", err)
	}
	if ch.X != 7 || ch.Z != -3 {
		t.Fatalf("unexpected coords (%d,%d)", ch.X, ch.Z)
	}
	if got := ch.GetBlockState(0, -64, 0); got != 1 {
		t.Errorf("sec0 state = %d, want 1", got)
	}
	if got := ch.GetBlockState(1, -64+16+3, 2); got != 42 {
		t.Errorf("sec1 state = %d, want 42", got)
	}
	if got := ch.GetBlockState(0, -64+32, 0); got != 12345 {
		t.Errorf("sec2 direct state = %d, want 12345", got)
	}
}

func TestHandleLoginAndGameEvent(t *testing.T) {
	w := New()
	var buf bytes.Buffer
	_, _ = pk.Int(99).WriteTo(&buf)           // playerId
	_, _ = pk.Boolean(false).WriteTo(&buf)    // hardcore
	_, _ = pk.VarInt(1).WriteTo(&buf)         // levels count
	_, _ = pk.String("minecraft:overworld").WriteTo(&buf)
	_, _ = pk.VarInt(20).WriteTo(&buf)        // maxPlayers
	_, _ = pk.VarInt(10).WriteTo(&buf)        // chunkRadius
	_, _ = pk.VarInt(10).WriteTo(&buf)        // simulationDistance
	_, _ = pk.Boolean(false).WriteTo(&buf)    // reducedDebugInfo
	_, _ = pk.Boolean(true).WriteTo(&buf)     // showDeathScreen
	_, _ = pk.Boolean(false).WriteTo(&buf)    // doLimitedCrafting
	// CommonPlayerSpawnInfo
	_, _ = pk.VarInt(0).WriteTo(&buf)                       // dimensionType holder
	_, _ = pk.String("minecraft:overworld").WriteTo(&buf)   // dimension
	_, _ = pk.VarInt(2).WriteTo(&buf)                       // gameType = ADVENTURE (2)
	_, _ = pk.VarInt(0).WriteTo(&buf)                       // previousGameType optional (empty)
	_, _ = pk.Boolean(false).WriteTo(&buf)                  // isFlat
	_, _ = pk.Boolean(false).WriteTo(&buf)                  // lastDeathLocation
	_, _ = pk.VarInt(0).WriteTo(&buf)                       // portalCooldown
	_, _ = pk.VarInt(63).WriteTo(&buf)                      // seaLevel
	_, _ = pk.Boolean(false).WriteTo(&buf)                  // onlineMode
	_, _ = pk.Boolean(false).WriteTo(&buf)                  // enforcesSecureChat

	w.HandlePacket(pk.Packet{ID: proto.S2CPlayLogin, Data: buf.Bytes()})
	if w.EntityID != 99 {
		t.Errorf("EntityID = %d, want 99", w.EntityID)
	}
	if w.GameMode != "adventure" {
		t.Errorf("GameMode = %q, want adventure", w.GameMode)
	}
	if w.Dimension != "overworld" {
		t.Errorf("Dimension = %q, want overworld", w.Dimension)
	}

	// Now switch via GameEvent
	w.HandlePacket(pk.Marshal(proto.S2CPlayGameEvent, pk.UnsignedByte(3), pk.Float(0)))
	if w.GameMode != "survival" {
		t.Errorf("GameMode after GameEvent = %q, want survival", w.GameMode)
	}
}

func TestHandlePlayerInfoUpdate(t *testing.T) {
	w := New()
	u1 := uuid.New()
	u2 := uuid.New()
	w.Entities[10] = &Entity{ID: 10, UUID: u1, TypeName: "player"}

	var buf bytes.Buffer
	// actions: ADD_PLAYER(0x01) | UPDATE_GAME_MODE(0x04) | UPDATE_LISTED(0x08) | UPDATE_LATENCY(0x10)
	buf.WriteByte(0x01 | 0x04 | 0x08 | 0x10)
	_, _ = pk.VarInt(2).WriteTo(&buf)
	// Entry 1
	_, _ = pk.UUID(u1).WriteTo(&buf)
	_, _ = pk.String("minorcell").WriteTo(&buf)
	_, _ = pk.VarInt(0).WriteTo(&buf) // 0 properties
	_, _ = pk.VarInt(2).WriteTo(&buf) // adventure
	_, _ = pk.Boolean(true).WriteTo(&buf)
	_, _ = pk.VarInt(15).WriteTo(&buf)
	// Entry 2
	_, _ = pk.UUID(u2).WriteTo(&buf)
	_, _ = pk.String("Moo_Agent").WriteTo(&buf)
	_, _ = pk.VarInt(0).WriteTo(&buf)
	_, _ = pk.VarInt(2).WriteTo(&buf)
	_, _ = pk.Boolean(true).WriteTo(&buf)
	_, _ = pk.VarInt(5).WriteTo(&buf)

	w.HandlePacket(pk.Packet{ID: proto.S2CPlayPlayerInfoUpdate, Data: buf.Bytes()})
	if w.Players[u1] != "minorcell" || w.Players[u2] != "Moo_Agent" {
		t.Fatalf("unexpected players map: %+v", w.Players)
	}
	if w.Entities[10].PlayerName != "minorcell" {
		t.Errorf("entity PlayerName = %q, want minorcell", w.Entities[10].PlayerName)
	}
}

func TestHandleMoveEntityAndPositionSync(t *testing.T) {
	w := New()
	w.Entities[5] = &Entity{ID: 5, X: 10, Y: 64, Z: 20}

	// Linear MoveEntityPos: props = (0 << 1) | 1 (onGround=true, stepCount=0)
	w.HandlePacket(pk.Marshal(
		proto.S2CPlayMoveEntityPos,
		pk.VarInt(5),
		pk.VarInt(1),
		pk.Short(4096), pk.Short(-2048), pk.Short(8192),
	))
	e := w.Entities[5]
	if math.Abs(e.X-11.0) > 1e-6 || math.Abs(e.Y-63.5) > 1e-6 || math.Abs(e.Z-22.0) > 1e-6 {
		t.Fatalf("after linear MoveEntityPos: (%.3f,%.3f,%.3f)", e.X, e.Y, e.Z)
	}

	// Stepped MoveEntityPosRot: props = (2 << 1) | 1 (onGround=true, stepCount=2)
	var buf bytes.Buffer
	_, _ = pk.VarInt(5).WriteTo(&buf)
	_, _ = pk.VarInt((2 << 1) | 1).WriteTo(&buf)
	_, _ = pk.Boolean(true).WriteTo(&buf) // startImmediately
	// step 1
	_, _ = pk.VarInt(0).WriteTo(&buf)
	_, _ = pk.Short(2048).WriteTo(&buf)
	_, _ = pk.Short(0).WriteTo(&buf)
	_, _ = pk.Short(0).WriteTo(&buf)
	// step 2
	_, _ = pk.VarInt(1).WriteTo(&buf)
	_, _ = pk.Short(2048).WriteTo(&buf)
	_, _ = pk.Short(0).WriteTo(&buf)
	_, _ = pk.Short(-4096).WriteTo(&buf)
	// yRot, xRot
	_, _ = pk.Byte(64).WriteTo(&buf) // 90 deg
	_, _ = pk.Byte(0).WriteTo(&buf)
	w.HandlePacket(pk.Packet{ID: proto.S2CPlayMoveEntityPosRot, Data: buf.Bytes()})
	if math.Abs(e.X-12.0) > 1e-6 || math.Abs(e.Z-21.0) > 1e-6 || math.Abs(float64(e.Yaw-90.0)) > 1e-3 {
		t.Fatalf("after stepped MoveEntityPosRot: (%.3f,%.3f,%.3f yaw=%.1f)", e.X, e.Y, e.Z, e.Yaw)
	}

	// EntityPositionSync (LINEAR)
	w.HandlePacket(pk.Marshal(
		proto.S2CPlayEntityPositionSync,
		pk.VarInt(5),
		pk.VarInt(0), // LINEAR
		pk.Double(100.5), pk.Double(70.0), pk.Double(-50.25),
		pk.Float(180.0), pk.Float(15.0), pk.Float(180.0),
		pk.Boolean(true),
	))
	if e.X != 100.5 || e.Y != 70.0 || e.Z != -50.25 || e.Yaw != 180.0 {
		t.Fatalf("after EntityPositionSync: %+v", e)
	}
}

func TestHandleSetTime(t *testing.T) {
	w := New()
	w.HandlePacket(pk.Marshal(
		proto.S2CPlaySetTime,
		pk.Long(500000),
		pk.VarInt(1), // 1 clock update
		pk.VarInt(0), // overworld clock
		pk.VarLong(24000*10+6000),
		pk.Float(0),
		pk.Float(1),
	))
	if w.GameTime != 500000 || w.DayTime != 6000 {
		t.Fatalf("GameTime=%d DayTime=%d, want 500000 / 6000", w.GameTime, w.DayTime)
	}
}

func TestBlockHeightAndPredicates(t *testing.T) {
	cases := []struct {
		name string
		want float64
	}{
		{"air", 0},
		{"water", 0},
		{"short_grass", 0},
		{"oak_slab", 0.5},
		{"stone_brick_slab", 0.5},
		{"red_bed", 0.5625},
		{"oak_fence", 1.5},
		{"cobblestone_wall", 1.5},
		{"oak_fence_gate", 1.5},
		{"stone", 1.0},
		{"oak_stairs", 1.0},
	}
	for _, tc := range cases {
		if got := BlockHeight(tc.name); got != tc.want {
			t.Errorf("BlockHeight(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
	if !IsSlab("oak_slab") || IsSlab("oak_planks") {
		t.Errorf("IsSlab unexpected")
	}
	if !IsStair("oak_stairs") || IsStair("oak_planks") {
		t.Errorf("IsStair unexpected")
	}
}

func TestHandleSetEntityDataSleeping(t *testing.T) {
	w := New()
	w.EntityID = 42
	w.Entities[99] = &Entity{ID: 99, TypeName: "villager"}

	// Self packet: idx 0 (BYTE=0), idx 3 (BOOLEAN=10), idx 4 (BOOLEAN=10), idx 6 (POSE=21 -> SLEEPING=2)
	selfPkt := pk.Marshal(
		proto.S2CPlaySetEntityData,
		pk.VarInt(42),
		pk.UnsignedByte(0), pk.VarInt(0), pk.UnsignedByte(0),
		pk.UnsignedByte(3), pk.VarInt(10), pk.Boolean(false),
		pk.UnsignedByte(4), pk.VarInt(10), pk.Boolean(false),
		pk.UnsignedByte(6), pk.VarInt(21), pk.VarInt(2),
		pk.UnsignedByte(0xFF),
	)
	w.HandlePacket(selfPkt)
	if !w.Sleeping {
		t.Fatalf("expected self Sleeping=true after POSE=2 preceded by BOOLEAN(ser=10)")
	}

	// Villager packet: idx 5 (BOOLEAN=10), idx 6 (POSE=21 -> SLEEPING=2)
	vilPkt := pk.Marshal(
		proto.S2CPlaySetEntityData,
		pk.VarInt(99),
		pk.UnsignedByte(5), pk.VarInt(10), pk.Boolean(false),
		pk.UnsignedByte(6), pk.VarInt(21), pk.VarInt(2),
		pk.UnsignedByte(0xFF),
	)
	w.HandlePacket(vilPkt)
	if !w.Entities[99].Sleeping {
		t.Fatalf("expected villager Sleeping=true after POSE=2")
	}

	// Wake up via POSE=0 (STANDING)
	wakePkt := pk.Marshal(
		proto.S2CPlaySetEntityData,
		pk.VarInt(42),
		pk.UnsignedByte(6), pk.VarInt(21), pk.VarInt(0),
		pk.UnsignedByte(0xFF),
	)
	w.HandlePacket(wakePkt)
	if w.Sleeping {
		t.Fatalf("expected self Sleeping=false after POSE=0")
	}
}
