package proto

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tnze/go-mc/nbt"
	mcnet "github.com/Tnze/go-mc/net"
	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/google/uuid"
)

func encodeNBTText(t *testing.T, v any) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := nbt.NewEncoder(&buf)
	enc.NetworkFormat(true)
	if err := enc.Encode(v, ""); err != nil {
		t.Fatalf("nbt encode failed: %v", err)
	}
	return buf.Bytes()
}

func decodeLpVec3ForTest(t *testing.T, data []byte) (float64, float64, float64, int) {
	t.Helper()
	if len(data) == 0 {
		t.Fatalf("empty LpVec3")
	}
	if data[0] == 0 {
		return 0, 0, 0, 1
	}
	if len(data) < 6 {
		t.Fatalf("short LpVec3: len=%d", len(data))
	}
	b0 := data[0]
	b1 := data[1]
	hi := uint32(data[2])<<24 | uint32(data[3])<<16 | uint32(data[4])<<8 | uint32(data[5])
	packed := uint64(b0) | (uint64(b1) << 8) | (uint64(hi) << 16)
	scale := int64(b0 & 3)
	consumed := 6
	if b0&4 != 0 {
		r := bytes.NewReader(data[6:])
		var extra pk.VarInt
		n, err := extra.ReadFrom(r)
		if err != nil {
			t.Fatalf("read LpVec3 extra scale: %v", err)
		}
		scale |= int64(extra) << 2
		consumed += int(n)
	}
	unpack := func(bits uint64) float64 {
		v := float64(bits&0x7FFF) / 32766.0
		return (v*2.0 - 1.0) * float64(scale)
	}
	return unpack(packed >> 3), unpack(packed >> 18), unpack(packed >> 33), consumed
}

func TestLpVec3WriteTo(t *testing.T) {
	t.Run("zero and sub-threshold encode as single 0 byte", func(t *testing.T) {
		for _, v := range []LpVec3{
			{0, 0, 0},
			{1e-6, -2e-6, 3e-5},
		} {
			var buf bytes.Buffer
			n, err := v.WriteTo(&buf)
			if err != nil {
				t.Fatalf("WriteTo(%+v) error: %v", v, err)
			}
			if n != 1 || !bytes.Equal(buf.Bytes(), []byte{0}) {
				t.Fatalf("WriteTo(%+v) = n:%d %x, want n:1 [00]", v, n, buf.Bytes())
			}
		}
	})

	t.Run("scale<=3 encodes in 6 bytes without continuation", func(t *testing.T) {
		v := LpVec3{X: 1.5, Y: -2.25, Z: 2.9}
		var buf bytes.Buffer
		n, err := v.WriteTo(&buf)
		if err != nil {
			t.Fatalf("WriteTo error: %v", err)
		}
		if n != 6 || buf.Len() != 6 {
			t.Fatalf("got len %d (n=%d), want 6", buf.Len(), n)
		}
		x, y, z, consumed := decodeLpVec3ForTest(t, buf.Bytes())
		if consumed != 6 {
			t.Fatalf("consumed = %d, want 6", consumed)
		}
		if math.Abs(x-v.X) > 1e-3 || math.Abs(y-v.Y) > 1e-3 || math.Abs(z-v.Z) > 1e-3 {
			t.Fatalf("round-trip got (%v,%v,%v), want (%v,%v,%v)", x, y, z, v.X, v.Y, v.Z)
		}
	})

	t.Run("scale>3 encodes with VarInt continuation", func(t *testing.T) {
		v := LpVec3{X: -12.4, Y: 4.0, Z: 500.25}
		var buf bytes.Buffer
		n, err := v.WriteTo(&buf)
		if err != nil {
			t.Fatalf("WriteTo error: %v", err)
		}
		if n <= 6 || int64(buf.Len()) != n {
			t.Fatalf("expected >6 bytes, got n=%d len=%d", n, buf.Len())
		}
		x, y, z, consumed := decodeLpVec3ForTest(t, buf.Bytes())
		if consumed != buf.Len() {
			t.Fatalf("consumed = %d, buf.Len = %d", consumed, buf.Len())
		}
		if math.Abs(x-v.X) > 0.05 || math.Abs(y-v.Y) > 0.05 || math.Abs(z-v.Z) > 0.05 {
			t.Fatalf("round-trip got (%v,%v,%v), want (%v,%v,%v)", x, y, z, v.X, v.Y, v.Z)
		}
	})

	t.Run("write error propagation", func(t *testing.T) {
		ew := &errWriter{failAfter: 2}
		if _, err := (LpVec3{X: 10, Y: 0, Z: 0}).WriteTo(ew); err == nil {
			t.Fatal("expected write error")
		}
	})
}

type errWriter struct {
	written   int
	failAfter int
}

func (e *errWriter) Write(p []byte) (int, error) {
	if e.written+len(p) > e.failAfter {
		return 0, errors.New("write boom")
	}
	e.written += len(p)
	return len(p), nil
}

func TestOfflineUUID(t *testing.T) {
	u1 := OfflineUUID("Steve")
	u2 := OfflineUUID("Steve")
	u3 := OfflineUUID("Alex")
	if u1 != u2 {
		t.Fatalf("OfflineUUID not deterministic: %s vs %s", u1, u2)
	}
	if u1 == u3 {
		t.Fatalf("OfflineUUID collision between Steve and Alex")
	}
	if u1.Version() != 3 || u1.Variant() != uuid.RFC4122 {
		t.Fatalf("OfflineUUID version=%v variant=%v, want v3 RFC4122", u1.Version(), u1.Variant())
	}
}

func TestActionsConstantsDistinct(t *testing.T) {
	vals := []int32{
		PlayerActionStartDestroyBlock,
		PlayerActionAbortDestroyBlock,
		PlayerActionStopDestroyBlock,
		PlayerActionDropAllItems,
		PlayerActionDropItem,
		PlayerActionReleaseUseItem,
		PlayerActionCancelUseItem,
		PlayerActionSwapItemWithOffhand,
	}
	seen := make(map[int32]bool, len(vals))
	for _, v := range vals {
		if seen[v] {
			t.Fatalf("duplicate PlayerAction constant: %d", v)
		}
		seen[v] = true
	}
	if PlayerActionStartDestroyBlock != 0 || PlayerActionAbortDestroyBlock != 2 {
		t.Fatalf("unexpected MC 26.4.1 shifted PlayerAction constants")
	}
}

func TestReadNBTTextAndChatDecoders(t *testing.T) {
	comp := map[string]any{
		"text": "Hello ",
		"extra": []any{
			map[string]any{
				"translate": "chat.type.text",
				"with":      []string{"Alice", "42"},
			},
		},
	}
	raw := encodeNBTText(t, comp)
	got, err := ReadNBTText(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("ReadNBTText error: %v", err)
	}
	want := "Hello chat.type.text(Alice42)"
	if got != want {
		t.Fatalf("ReadNBTText = %q, want %q", got, want)
	}

	// System chat with overlay=true
	var sysBuf bytes.Buffer
	sysBuf.Write(encodeNBTText(t, "Low HP!"))
	_, _ = pk.Boolean(true).WriteTo(&sysBuf)
	msg, overlay := decodeSystemChat(sysBuf.Bytes())
	if msg != "Low HP!" || !overlay {
		t.Fatalf("decodeSystemChat = (%q, %v), want (%q, true)", msg, overlay, "Low HP!")
	}

	// Malformed system chat returns error marker, not panic
	badMsg, badOverlay := decodeSystemChat([]byte{0xFF})
	if !strings.HasPrefix(badMsg, "<nbt-err:") || badOverlay {
		t.Fatalf("decodeSystemChat(malformed) = (%q, %v)", badMsg, badOverlay)
	}

	// decodeTextComponent fallback to <raw:...>
	if dc := decodeTextComponent([]byte{0xFF, 0x02, 0x03}); !strings.HasPrefix(dc, "<raw:ff0203>") {
		t.Fatalf("decodeTextComponent fallback = %q", dc)
	}
}

func TestPlayerInfoAndPlayerChatDecoding(t *testing.T) {
	c := &Client{playerNames: make(map[uuid.UUID]string)}
	u1 := uuid.New()
	u2 := uuid.New()

	// Build PlayerInfoUpdate with 2 entries and multiple action flags (0x01|0x02|0x04|0x08|0x10|0x20|0x40|0x80)
	var infoBuf bytes.Buffer
	infoBuf.WriteByte(0xFF)
	_, _ = pk.VarInt(2).WriteTo(&infoBuf)

	writeEntry := func(u uuid.UUID, name string) {
		_, _ = pk.UUID(u).WriteTo(&infoBuf)
		_, _ = pk.String(name).WriteTo(&infoBuf)
		_, _ = pk.VarInt(1).WriteTo(&infoBuf) // 1 property
		_, _ = pk.String("textures").WriteTo(&infoBuf)
		_, _ = pk.String("val").WriteTo(&infoBuf)
		_, _ = pk.Boolean(true).WriteTo(&infoBuf)
		_, _ = pk.String("sig").WriteTo(&infoBuf)
		// bit 1: INITIALIZE_CHAT
		_, _ = pk.Boolean(true).WriteTo(&infoBuf)
		_, _ = pk.UUID(u).WriteTo(&infoBuf)
		_, _ = pk.Long(12345).WriteTo(&infoBuf)
		_, _ = pk.VarInt(3).WriteTo(&infoBuf)
		infoBuf.Write([]byte{1, 2, 3})
		_, _ = pk.VarInt(2).WriteTo(&infoBuf)
		infoBuf.Write([]byte{4, 5})
		// bit 2..7
		_, _ = pk.VarInt(0).WriteTo(&infoBuf)
		_, _ = pk.Boolean(true).WriteTo(&infoBuf)
		_, _ = pk.VarInt(25).WriteTo(&infoBuf)
		_, _ = pk.Boolean(true).WriteTo(&infoBuf)
		infoBuf.Write(encodeNBTText(t, name+"Display"))
		_, _ = pk.VarInt(1).WriteTo(&infoBuf)
		_, _ = pk.Boolean(true).WriteTo(&infoBuf)
	}
	writeEntry(u1, "Alice")
	writeEntry(u2, "Bob")

	c.trackPlayerNamesFromInfoUpdate(infoBuf.Bytes())
	if c.playerNames[u1] != "Alice" || c.playerNames[u2] != "Bob" {
		t.Fatalf("playerNames = %+v, want Alice & Bob", c.playerNames)
	}

	// Build S2CPlayPlayerChat with signature, lastSeen (one cached, one 256B), unsignedContent, partially filtered mask, bound name
	var chatBuf bytes.Buffer
	_, _ = pk.VarInt(1).WriteTo(&chatBuf)           // globalIndex
	_, _ = pk.UUID(u1).WriteTo(&chatBuf)          // sender
	_, _ = pk.VarInt(0).WriteTo(&chatBuf)           // index
	_, _ = pk.Boolean(true).WriteTo(&chatBuf)       // hasSig
	chatBuf.Write(make([]byte, 256))                // 256-byte signature
	_, _ = pk.String("signed body").WriteTo(&chatBuf)
	_, _ = pk.Long(1000).WriteTo(&chatBuf)          // timestamp
	_, _ = pk.Long(99).WriteTo(&chatBuf)            // salt
	_, _ = pk.VarInt(2).WriteTo(&chatBuf)           // lsCount=2
	_, _ = pk.VarInt(1).WriteTo(&chatBuf)           // cached id
	_, _ = pk.VarInt(0).WriteTo(&chatBuf)           // inline 256B sig
	chatBuf.Write(make([]byte, 256))
	_, _ = pk.Boolean(true).WriteTo(&chatBuf)       // hasUnsigned
	chatBuf.Write(encodeNBTText(t, "formatted body"))
	_, _ = pk.VarInt(2).WriteTo(&chatBuf)           // PARTIALLY_FILTERED
	_, _ = pk.VarInt(1).WriteTo(&chatBuf)           // 1 long in bitset
	chatBuf.Write(make([]byte, 8))
	_, _ = pk.VarInt(1).WriteTo(&chatBuf)           // chatType holder > 0
	chatBuf.Write(encodeNBTText(t, "Sir Alice"))

	sender, msg, ok := c.decodePlayerChat(chatBuf.Bytes())
	if !ok || sender != "Sir Alice" || msg != "formatted body" {
		t.Fatalf("decodePlayerChat = (%q, %q, %v), want (Sir Alice, formatted body, true)", sender, msg, ok)
	}

	// Disguised chat
	var disBuf bytes.Buffer
	disBuf.Write(encodeNBTText(t, "server announcement"))
	_, _ = pk.VarInt(1).WriteTo(&disBuf)
	disBuf.Write(encodeNBTText(t, "System"))
	ds, dm, dok := decodeDisguisedChat(disBuf.Bytes())
	if !dok || ds != "System" || dm != "server announcement" {
		t.Fatalf("decodeDisguisedChat = (%q, %q, %v)", ds, dm, dok)
	}
}

func newPipeClient(t *testing.T) (*Client, *mcnet.Conn, func()) {
	t.Helper()
	clientRaw, serverRaw := net.Pipe()
	cConn := mcnet.WrapConn(clientRaw)
	sConn := mcnet.WrapConn(serverRaw)
	c := &Client{
		conn:        cConn,
		Username:    "Tester",
		UUID:        OfflineUUID("Tester"),
		playerNames: make(map[uuid.UUID]string),
	}
	cleanup := func() {
		_ = cConn.Close()
		_ = sConn.Close()
	}
	return c, sConn, cleanup
}

func TestHandshakeAndLoginFlows(t *testing.T) {
	t.Run("success with compression via apply_options and custom query", func(t *testing.T) {
		c, srv, cleanup := newPipeClient(t)
		defer cleanup()

		errCh := make(chan error, 1)
		go func() {
			errCh <- c.handshakeAndLogin("127.0.0.1", 25565)
		}()

		var p pk.Packet
		// Expect Handshake
		if err := srv.ReadPacket(&p); err != nil || p.ID != C2SHandshakeIntention {
			t.Fatalf("expected Handshake, got id=%v err=%v", p.ID, err)
		}
		// Expect LoginHello
		if err := srv.ReadPacket(&p); err != nil || p.ID != C2SLoginHello {
			t.Fatalf("expected LoginHello, got id=%v err=%v", p.ID, err)
		}
		// Send SetupCompression(256)
		if err := srv.WritePacket(pk.Marshal(S2CLoginSetupCompression, pk.VarInt(256))); err != nil {
			t.Fatal(err)
		}
		// Send CustomQuery(7)
		if err := srv.WritePacket(pk.Marshal(S2CLoginCustomQuery, pk.VarInt(7), pk.String("test:ch"))); err != nil {
			t.Fatal(err)
		}
		if err := srv.ReadPacket(&p); err != nil || p.ID != C2SLoginCustomQueryAnswer {
			t.Fatalf("expected CustomQueryAnswer, got id=%v err=%v", p.ID, err)
		}
		// Send ApplyOptions(0x02) -> triggers compression
		if err := srv.WritePacket(pk.Marshal(S2CLoginApplyOptions, pk.Byte(0x02))); err != nil {
			t.Fatal(err)
		}
		if err := srv.ReadPacket(&p); err != nil || p.ID != C2SLoginOptionsApplied {
			t.Fatalf("expected OptionsApplied, got id=%v err=%v", p.ID, err)
		}
		srv.SetThreshold(256)
		// Send LoginFinished
		assignedUUID := uuid.New()
		if err := srv.WritePacket(pk.Marshal(S2CLoginLoginFinished, pk.UUID(assignedUUID), pk.String("Renamed"), pk.VarInt(0))); err != nil {
			t.Fatal(err)
		}
		if err := srv.ReadPacket(&p); err != nil || p.ID != C2SLoginLoginAcknowledged {
			t.Fatalf("expected LoginAcknowledged, got id=%v err=%v", p.ID, err)
		}
		if err := <-errCh; err != nil {
			t.Fatalf("handshakeAndLogin failed: %v", err)
		}
		if c.Username != "Renamed" || c.UUID != assignedUUID {
			t.Fatalf("identity = (%q, %s), want (Renamed, %s)", c.Username, c.UUID, assignedUUID)
		}
	})

	t.Run("disconnect and encryption key errors", func(t *testing.T) {
		c, srv, cleanup := newPipeClient(t)
		defer cleanup()

		errCh := make(chan error, 1)
		go func() {
			errCh <- c.handshakeAndLogin("127.0.0.1", 25565)
		}()
		var p pk.Packet
		_ = srv.ReadPacket(&p)
		_ = srv.ReadPacket(&p)
		_ = srv.WritePacket(pk.Marshal(S2CLoginLoginDisconnect, pk.String(`{"text":"banned"}`)))
		if err := <-errCh; err == nil || !strings.Contains(err.Error(), "login disconnect: ") {
			t.Fatalf("expected login disconnect error, got %v", err)
		}

		c2, srv2, cleanup2 := newPipeClient(t)
		defer cleanup2()
		errCh2 := make(chan error, 1)
		go func() {
			errCh2 <- c2.handshakeAndLogin("127.0.0.1", 25565)
		}()
		_ = srv2.ReadPacket(&p)
		_ = srv2.ReadPacket(&p)
		_ = srv2.WritePacket(pk.Marshal(S2CLoginKey, pk.String("")))
		if err := <-errCh2; err == nil || !strings.Contains(err.Error(), "online-mode encryption") {
			t.Fatalf("expected encryption error, got %v", err)
		}
	})
}

func TestConfigureFlow(t *testing.T) {
	c, srv, cleanup := newPipeClient(t)
	defer cleanup()

	errCh := make(chan error, 1)
	go func() {
		errCh <- c.configure()
	}()

	var p pk.Packet
	// Expect ClientInformation
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SConfigurationClientInformation {
		t.Fatalf("expected ClientInformation, got id=%v err=%v", p.ID, err)
	}
	// KeepAlive
	_ = srv.WritePacket(pk.Marshal(S2CConfigurationKeepAlive, pk.Long(42)))
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SConfigurationKeepAlive {
		t.Fatalf("expected KeepAlive reply, got id=%v err=%v", p.ID, err)
	}
	// Ping
	_ = srv.WritePacket(pk.Marshal(S2CConfigurationPing, pk.Int(77)))
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SConfigurationPong {
		t.Fatalf("expected Pong reply, got id=%v err=%v", p.ID, err)
	}
	// SelectKnownPacks
	_ = srv.WritePacket(pk.Marshal(S2CConfigurationSelectKnownPacks, pk.VarInt(0)))
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SConfigurationSelectKnownPacks {
		t.Fatalf("expected SelectKnownPacks reply, got id=%v err=%v", p.ID, err)
	}
	// ResourcePackPush (required=true -> ACCEPTED + SUCCESSFULLY_LOADED)
	packID := uuid.New()
	_ = srv.WritePacket(pk.Marshal(S2CConfigurationResourcePackPush, pk.UUID(packID), pk.String("http://x"), pk.String("abc"), pk.Boolean(true)))
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SConfigurationResourcePack {
		t.Fatalf("expected ResourcePack ACCEPTED, got id=%v err=%v", p.ID, err)
	}
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SConfigurationResourcePack {
		t.Fatalf("expected ResourcePack LOADED, got id=%v err=%v", p.ID, err)
	}
	// CodeOfConduct
	_ = srv.WritePacket(pk.Marshal(S2CConfigurationCodeOfConduct, pk.String("be nice")))
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SConfigurationAcceptCodeOfConduct {
		t.Fatalf("expected AcceptCodeOfConduct, got id=%v err=%v", p.ID, err)
	}
	// FinishConfiguration
	_ = srv.WritePacket(pk.Marshal(S2CConfigurationFinishConfiguration))
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SConfigurationFinishConfiguration {
		t.Fatalf("expected FinishConfiguration ack, got id=%v err=%v", p.ID, err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("configure failed: %v", err)
	}
}

func TestRunPlayAndOutboundHelpers(t *testing.T) {
	c, srv, cleanup := newPipeClient(t)
	defer cleanup()

	var (
		mu         sync.Mutex
		loginID    int32
		positions  []PlayerPos
		healths    []HealthState
		deaths     []string
		sysChats   []string
		playerChat []string
		rawIDs     []int32
		respawnRaw int
	)
	c.Handlers = Handlers{
		GetLivePos: func() (float64, float64, float64, float32, float32) {
			return 100, 64, -50, 90, 10
		},
		OnLogin:          func(id int32) { mu.Lock(); loginID = id; mu.Unlock() },
		OnPlayerPosition: func(pos PlayerPos) { mu.Lock(); positions = append(positions, pos); mu.Unlock() },
		OnHealth:         func(h HealthState) { mu.Lock(); healths = append(healths, h); mu.Unlock() },
		OnCombatKill:     func(m string) { mu.Lock(); deaths = append(deaths, m); mu.Unlock() },
		OnSystemChat:     func(m string, overlay bool) { mu.Lock(); sysChats = append(sysChats, m); mu.Unlock() },
		OnPlayerChat:     func(s, m string) { mu.Lock(); playerChat = append(playerChat, s+":"+m); mu.Unlock() },
		OnRawPacket: func(p pk.Packet) {
			mu.Lock()
			rawIDs = append(rawIDs, p.ID)
			if p.ID == S2CPlayRespawn {
				respawnRaw++
			}
			mu.Unlock()
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- c.RunPlay(ctx)
	}()

	var p pk.Packet
	// 1. Login
	_ = srv.WritePacket(pk.Marshal(S2CPlayLogin, pk.Int(123)))
	// 2. KeepAlive + Ping + ChunkBatchFinished
	_ = srv.WritePacket(pk.Marshal(S2CPlayKeepAlive, pk.Long(555)))
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SPlayKeepAlive {
		t.Fatalf("expected PlayKeepAlive, got id=%v err=%v", p.ID, err)
	}
	_ = srv.WritePacket(pk.Marshal(S2CPlayPing, pk.Int(88)))
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SPlayPong {
		t.Fatalf("expected PlayPong, got id=%v err=%v", p.ID, err)
	}
	_ = srv.WritePacket(pk.Marshal(S2CPlayChunkBatchFinished, pk.VarInt(4)))
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SPlayChunkBatchReceived {
		t.Fatalf("expected ChunkBatchReceived, got id=%v err=%v", p.ID, err)
	}

	// 3. Relative PlayerPosition -> AcceptTeleportation + PlayerLoaded
	_ = srv.WritePacket(pk.Marshal(
		S2CPlayPlayerPosition,
		pk.VarInt(9),
		pk.Double(5), pk.Double(-2), pk.Double(10),
		pk.Double(0), pk.Double(0), pk.Double(0),
		pk.Float(45), pk.Float(-5),
		pk.Int(0x1F), // all relative
	))
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SPlayAcceptTeleportation {
		t.Fatalf("expected AcceptTeleportation, got id=%v err=%v", p.ID, err)
	}
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SPlayPlayerLoaded {
		t.Fatalf("expected PlayerLoaded, got id=%v err=%v", p.ID, err)
	}

	// 4. Health, CombatKill, SystemChat, DisguisedChat, WinGame (OnWinGame==nil -> SendRespawn)
	_ = srv.WritePacket(pk.Marshal(S2CPlaySetHealth, pk.Float(14.5), pk.VarInt(18), pk.Float(2.5)))
	var killBuf bytes.Buffer
	_, _ = pk.VarInt(123).WriteTo(&killBuf)
	killBuf.Write(encodeNBTText(t, "slain by zombie"))
	_ = srv.WritePacket(pk.Packet{
		ID:   S2CPlayPlayerCombatKill,
		Data: killBuf.Bytes(),
	})
	_ = srv.WritePacket(pk.Packet{
		ID:   S2CPlaySystemChat,
		Data: append(encodeNBTText(t, "Welcome"), 0),
	})
	_ = srv.WritePacket(pk.Packet{
		ID:   S2CPlayDisguisedChat,
		Data: append(encodeNBTText(t, "hi all"), append([]byte{1}, encodeNBTText(t, "Server")...)...),
	})
	_ = srv.WritePacket(pk.Marshal(S2CPlayGameEvent, pk.UnsignedByte(4), pk.Float(0)))
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SPlayClientCommand {
		t.Fatalf("expected ClientCommand respawn on WinGame, got id=%v err=%v", p.ID, err)
	}

	// 5. ResourcePackPush (optional=false -> DECLINED), PlayerInfoUpdate+PlayerChat+PlayerInfoRemove, StartConfiguration
	packID := uuid.New()
	_ = srv.WritePacket(pk.Marshal(S2CPlayResourcePackPush, pk.UUID(packID), pk.String("http://p"), pk.String("h"), pk.Boolean(false)))
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SPlayResourcePack {
		t.Fatalf("expected C2SPlayResourcePack, got id=%v err=%v", p.ID, err)
	}

	// StartConfiguration -> C2SPlayConfigurationAcknowledged + C2SConfigurationClientInformation + FinishConfiguration
	_ = srv.WritePacket(pk.Marshal(S2CPlayStartConfiguration))
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SPlayConfigurationAcknowledged {
		t.Fatalf("expected ConfigurationAcknowledged, got id=%v err=%v", p.ID, err)
	}
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SConfigurationClientInformation {
		t.Fatalf("expected ClientInformation in reconfig, got id=%v err=%v", p.ID, err)
	}
	_ = srv.WritePacket(pk.Marshal(S2CConfigurationFinishConfiguration))
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SConfigurationFinishConfiguration {
		t.Fatalf("expected FinishConfiguration ack in reconfig, got id=%v err=%v", p.ID, err)
	}

	// 6. Outbound SendChat / SendCommand (must run asynchronously with net.Pipe)
	chatErrCh := make(chan error, 2)
	go func() {
		chatErrCh <- c.SendChat("hello world")
		chatErrCh <- c.SendChat("/tp 0 64 0")
	}()
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SPlayChat {
		t.Fatalf("expected C2SPlayChat, got id=%v err=%v", p.ID, err)
	}
	if err := srv.ReadPacket(&p); err != nil || p.ID != C2SPlayChatCommand {
		t.Fatalf("expected C2SPlayChatCommand, got id=%v err=%v", p.ID, err)
	}
	for i := 0; i < 2; i++ {
		if err := <-chatErrCh; err != nil {
			t.Fatal(err)
		}
	}

	// 7. Disconnect terminates RunPlay cleanly with decoded NBT message
	_ = srv.WritePacket(pk.Packet{
		ID:   S2CPlayDisconnect,
		Data: encodeNBTText(t, "bye"),
	})
	err := <-errCh
	if err == nil || !strings.Contains(err.Error(), "play disconnect: bye") {
		t.Fatalf("RunPlay exit = %v, want play disconnect: bye", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if loginID != 123 {
		t.Errorf("loginID = %d, want 123", loginID)
	}
	if len(positions) != 1 || positions[0].X != 105 || positions[0].Y != 62 || positions[0].Z != -40 ||
		positions[0].Yaw != 135 || positions[0].Pitch != 5 {
		t.Errorf("unexpected positions: %+v", positions)
	}
	if len(healths) != 1 || healths[0].Health != 14.5 || healths[0].Food != 18 {
		t.Errorf("unexpected healths: %+v", healths)
	}
	if len(deaths) != 1 || deaths[0] != "slain by zombie" {
		t.Errorf("unexpected deaths: %+v", deaths)
	}
	if len(sysChats) != 1 || sysChats[0] != "Welcome" {
		t.Errorf("unexpected sysChats: %+v", sysChats)
	}
	if len(playerChat) != 1 || playerChat[0] != "Server:hi all" {
		t.Errorf("unexpected playerChat: %+v", playerChat)
	}
	if len(rawIDs) == 0 {
		t.Errorf("expected OnRawPacket invocations")
	}
	_ = io.EOF
}

// TestRunPlayRespawnDispatchesOnRawPacketOnce exposes a real bug in client.go:
// S2CPlayRespawn invokes OnRawPacket inside its switch branch AND again after the switch.
func TestRunPlayRespawnDispatchesOnRawPacketOnce(t *testing.T) {
	c, srv, cleanup := newPipeClient(t)
	defer cleanup()

	var mu sync.Mutex
	respawnCount := 0
	c.Handlers = Handlers{
		OnRawPacket: func(p pk.Packet) {
			if p.ID == S2CPlayRespawn {
				mu.Lock()
				respawnCount++
				mu.Unlock()
			}
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- c.RunPlay(ctx)
	}()

	_ = srv.WritePacket(pk.Packet{ID: S2CPlayRespawn, Data: []byte{0}})
	_ = srv.WritePacket(pk.Packet{ID: S2CPlayDisconnect, Data: encodeNBTText(t, "done")})
	<-errCh

	mu.Lock()
	got := respawnCount
	mu.Unlock()
	if got != 1 {
		t.Fatalf("S2CPlayRespawn triggered OnRawPacket %d times, want 1", got)
	}
}

func TestGeneratedHelpers(t *testing.T) {
	if got := BlockNameByState(0); got != "air" {
		t.Errorf("BlockNameByState(0) = %q, want air", got)
	}
	if got := BlockNameByState(-1); got != "air" {
		t.Errorf("BlockNameByState(-1) = %q, want air", got)
	}
	if got := BlockFlagsByState(-1); got != 0 {
		t.Errorf("BlockFlagsByState(-1) = %d, want 0", got)
	}
	if got := ItemNameByID(-1); got != "unknown" {
		t.Errorf("ItemNameByID(-1) = %q, want unknown", got)
	}
	if got := EntityTypeNameByID(-1); got != "unknown" {
		t.Errorf("EntityTypeNameByID(-1) = %q, want unknown", got)
	}
	if _, ok := BlockProps("stone"); !ok {
		t.Errorf("BlockProps(stone) not found")
	}
	if _, ok := ItemProps("diamond_pickaxe"); !ok {
		t.Errorf("ItemProps(diamond_pickaxe) not found")
	}
	if _, ok := EntityProps("zombie"); !ok {
		t.Errorf("EntityProps(zombie) not found")
	}
	if len(AllEntityRuntimeProps()) == 0 || len(AllItemRuntimeProps()) == 0 {
		t.Errorf("expected non-empty runtime props maps")
	}
	if !BlockHasTag("oak_log", BlockTagLog) || BlockTagBits("oak_log") == 0 {
		t.Errorf("oak_log tag bits mismatch")
	}
	if !ItemHasTag("diamond_pickaxe", ItemTagPickaxe) || ItemTagBits("diamond_pickaxe") == 0 {
		t.Errorf("diamond_pickaxe tag bits mismatch")
	}
	if EntityTagBits("zombie") == 0 && EntityHasTag("zombie", 0) {
		t.Errorf("unexpected entity tag result")
	}
	if age, mature, ok := LookupCropAge(6874); !ok || age != 7 || !mature {
		t.Errorf("LookupCropAge(6874) = (%d, %v, %v), want (7, true, true)", age, mature, ok)
	}
	if _, _, ok := LookupCropAge(1); ok {
		t.Errorf("LookupCropAge(stone=1) should be ok=false")
	}
	if h := StateHinge(16869); h != "left" {
		t.Errorf("StateHinge(16869) = %q, want left", h)
	}
}
