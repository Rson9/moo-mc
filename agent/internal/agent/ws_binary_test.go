package agent

import (
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/klauspost/compress/zstd"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestWSBinaryProtocolFramesAndLiveStream(t *testing.T) {
	b := New(Config{Username: "yoo", DataDir: t.TempDir()})
	w := newFlatTestWorld(testBlockID(t, "stone"))
	w.EntityID = 1
	w.X, w.Y, w.Z = 12.5, 64.0, -8.5
	tps := 19.8
	b.mu.Lock()
	b.world = w
	b.online = true
	b.currentAction = "探索世界"
	b.telemetry.TPS = &tps
	b.mu.Unlock()
	b.Log("SYS", "yoo 已直连进入世界! entityID=1")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b.handleWorldWS(ctx, rw, r)
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial failed: %v", err)
	}
	defer conn.Close()

	// Expect initial 3 binary frames: 0x03 (Meta), 0x02 (Log snapshot), 0x01 (WorldState)
	seenTypes := map[byte]bool{}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for i := 0; i < 3; i++ {
		mt, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read frame %d failed: %v", i, err)
		}
		if mt != websocket.BinaryMessage || len(data) < 2 {
			t.Fatalf("expected binary frame, got type=%d len=%d", mt, len(data))
		}
		seenTypes[data[0]] = true
		if data[0] == wsFrameLogDelta {
			if data[1] != 0 {
				t.Fatalf("expected initial log frame mode=0 (snapshot), got %d", data[1])
			}
			cnt := binary.LittleEndian.Uint16(data[2:4])
			if cnt != 1 {
				t.Fatalf("expected 1 sanitized public log entry, got %d", cnt)
			}
		}
	}
	for _, ft := range []byte{wsFrameWorldState, wsFrameLogDelta, wsFrameMetaStatus} {
		if !seenTypes[ft] {
			t.Fatalf("missing initial frame type 0x%02x", ft)
		}
	}

	// Emit a new public log and verify incremental append frame (mode=1) arrives without polling!
	b.Log("CHAT", "[游戏公屏] <moo> 走起")
	gotAppend := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		if len(data) >= 4 && data[0] == wsFrameLogDelta && data[1] == 1 {
			gotAppend = true
			break
		}
	}
	if !gotAppend {
		t.Fatal("expected incremental log append frame (0x02, mode=1)")
	}
}

func TestHandleMapMemoryReturnsBinaryMMAPZstd(t *testing.T) {
	b := New(Config{Username: "yoo", DataDir: t.TempDir()})
	w := newFlatTestWorld(testBlockID(t, "stone"))
	w.X, w.Y, w.Z = 32, 65, -16
	w.VisitedChunks["overworld"] = map[world.ChunkKey]bool{
		{X: 2, Z: -1}: true,
		{X: 3, Z: -1}: true,
	}
	b.mu.Lock()
	b.world = w
	b.mu.Unlock()

	rr := httptest.NewRecorder()
	b.handleMapMemory(rr, httptest.NewRequest(http.MethodGet, "/api/map-memory", nil))
	if rr.Code != http.StatusOK || rr.Header().Get("Content-Encoding") != "zstd" {
		t.Fatalf("expected 200 zstd MMAP response, got code=%d enc=%q", rr.Code, rr.Header().Get("Content-Encoding"))
	}
	zdec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer zdec.Close()
	raw, err := zdec.DecodeAll(rr.Body.Bytes(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 28 || string(raw[0:4]) != "MMAP" {
		t.Fatalf("expected MMAP v1 binary header, got len=%d magic=%q", len(raw), string(raw[:min(4, len(raw))]))
	}
	nChunks := binary.LittleEndian.Uint32(raw[24:28])
	if nChunks != 2 {
		t.Fatalf("expected 2 visited chunks in MMAP binary, got %d", nChunks)
	}
}

func TestEncodeWorldStateBinSneakingFlagBit11(t *testing.T) {
	standBin := encodeWorldStateBin(&worldStateDTO{Online: true, Sneaking: false, Dim: "the_end"})
	sneakBin := encodeWorldStateBin(&worldStateDTO{Online: true, Sneaking: true, Dim: "the_end"})
	if len(standBin) != len(sneakBin) {
		t.Fatalf("expected 0-byte overhead for Sneaking flag bit 11, got %d vs %d", len(standBin), len(sneakBin))
	}
	standFlags := binary.LittleEndian.Uint16(standBin[1:3])
	sneakFlags := binary.LittleEndian.Uint16(sneakBin[1:3])
	if standFlags&(1<<11) != 0 {
		t.Fatalf("expected bit 11 clear when Sneaking=false, got 0x%04x", standFlags)
	}
	if sneakFlags&(1<<11) == 0 {
		t.Fatalf("expected bit 11 set when Sneaking=true, got 0x%04x", sneakFlags)
	}
}
