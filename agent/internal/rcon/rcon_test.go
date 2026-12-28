package rcon

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// readWirePacket decodes a raw Source RCON packet directly from wire bytes (independent of rcon.go helpers).
func readWirePacket(r io.Reader) (id int32, ptype int32, body string, err error) {
	var lenBuf [4]byte
	if _, err = io.ReadFull(r, lenBuf[:]); err != nil {
		return 0, 0, "", err
	}
	length := int32(binary.LittleEndian.Uint32(lenBuf[:]))
	if length < 10 || length > 1<<20 {
		return 0, 0, "", errors.New("bad wire length")
	}
	payload := make([]byte, length)
	if _, err = io.ReadFull(r, payload); err != nil {
		return 0, 0, "", err
	}
	id = int32(binary.LittleEndian.Uint32(payload[0:4]))
	ptype = int32(binary.LittleEndian.Uint32(payload[4:8]))
	body = string(payload[8 : length-2])
	return id, ptype, body, nil
}

// writeWirePacket writes a raw Source RCON packet to w.
func writeWirePacket(w io.Writer, id, ptype int32, body string) error {
	b := []byte(body)
	length := uint32(4 + 4 + len(b) + 2)
	buf := make([]byte, 4+length)
	binary.LittleEndian.PutUint32(buf[0:4], length)
	binary.LittleEndian.PutUint32(buf[4:8], uint32(id))
	binary.LittleEndian.PutUint32(buf[8:12], uint32(ptype))
	copy(buf[12:12+len(b)], b)
	_, err := w.Write(buf)
	return err
}

type mockRCONServer struct {
	ln       net.Listener
	mu       sync.Mutex
	password string
	sendAck0 bool // send an extra ptype=0 packet before ptype=2 auth response (Source RCON spec)
	handler  func(conn net.Conn, id int32, cmd string)
	wg       sync.WaitGroup
}

func startMockRCON(t *testing.T, password string, handler func(conn net.Conn, id int32, cmd string)) *mockRCONServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &mockRCONServer{
		ln:       ln,
		password: password,
		handler:  handler,
	}
	srv.wg.Add(1)
	go func() {
		defer srv.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			srv.wg.Add(1)
			go func(c net.Conn) {
				defer srv.wg.Done()
				defer c.Close()
				srv.serveConn(c)
			}(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		srv.wg.Wait()
	})
	return srv
}

func (s *mockRCONServer) addr() string {
	return s.ln.Addr().String()
}

func (s *mockRCONServer) setPassword(p string) {
	s.mu.Lock()
	s.password = p
	s.mu.Unlock()
}

func (s *mockRCONServer) serveConn(c net.Conn) {
	authed := false
	for {
		id, ptype, body, err := readWirePacket(c)
		if err != nil {
			return
		}
		if ptype == 3 {
			s.mu.Lock()
			want := s.password
			sendAck0 := s.sendAck0
			s.mu.Unlock()
			if sendAck0 {
				_ = writeWirePacket(c, id, 0, "")
			}
			if body == want {
				authed = true
				_ = writeWirePacket(c, id, 2, "")
			} else {
				_ = writeWirePacket(c, -1, 2, "")
				return
			}
			continue
		}
		if !authed || ptype != 2 {
			return
		}
		if s.handler != nil {
			s.handler(c, id, body)
		}
	}
}

func TestPacketFraming(t *testing.T) {
	raw := encodePacket(42, 3, "secret")
	// Expected length = 4(id) + 4(type) + 6(body) + 2(nulls) = 16
	if len(raw) != 20 {
		t.Fatalf("encoded len = %d, want 20", len(raw))
	}
	if got := binary.LittleEndian.Uint32(raw[0:4]); got != 16 {
		t.Fatalf("wire length field = %d, want 16", got)
	}
	if got := int32(binary.LittleEndian.Uint32(raw[4:8])); got != 42 {
		t.Fatalf("wire id = %d, want 42", got)
	}
	if got := int32(binary.LittleEndian.Uint32(raw[8:12])); got != 3 {
		t.Fatalf("wire ptype = %d, want 3", got)
	}
	if raw[len(raw)-2] != 0 || raw[len(raw)-1] != 0 {
		t.Fatalf("expected trailing 2 null bytes, got %v", raw[len(raw)-2:])
	}

	id, ptype, body, err := readPacket(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("readPacket error: %v", err)
	}
	if id != 42 || ptype != 3 || body != "secret" {
		t.Fatalf("got (%d, %d, %q), want (42, 3, %q)", id, ptype, body, "secret")
	}

	// Empty body packet (length == 10)
	empty := encodePacket(1, 2, "")
	id, ptype, body, err = readPacket(bytes.NewReader(empty))
	if err != nil || id != 1 || ptype != 2 || body != "" {
		t.Fatalf("empty packet got (%d, %d, %q, %v)", id, ptype, body, err)
	}

	// Invalid packet lengths (< 10 and > rconMaxPacketLen)
	for _, badLen := range []int32{0, 9, -1, rconMaxPacketLen + 1} {
		var hdr [4]byte
		binary.LittleEndian.PutUint32(hdr[:], uint32(badLen))
		if _, _, _, err := readPacket(bytes.NewReader(hdr[:])); err == nil {
			t.Errorf("expected error for length %d", badLen)
		}
	}

	// Truncated payload
	var hdr [4]byte
	binary.LittleEndian.PutUint32(hdr[:], 16)
	truncated := append(hdr[:], make([]byte, 5)...)
	if _, _, _, err := readPacket(bytes.NewReader(truncated)); err == nil {
		t.Fatal("expected error for truncated payload")
	}
}

func TestReadRconPasswordAndNewFromEnv(t *testing.T) {
	if got := readRconPassword(""); got != "" {
		t.Fatalf("empty path got %q, want empty", got)
	}
	if got := readRconPassword(filepath.Join(t.TempDir(), "missing.properties")); got != "" {
		t.Fatalf("missing file got %q, want empty", got)
	}

	dir := t.TempDir()
	propFile := filepath.Join(dir, "server.properties")
	content := "#Minecraft server properties\r\nrcon.port=25575\r\nrcon.password=  pass-123 \r\n"
	if err := os.WriteFile(propFile, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if got := readRconPassword(propFile); got != "pass-123" {
		t.Fatalf("readRconPassword = %q, want %q", got, "pass-123")
	}

	// Default env fallback
	t.Setenv("RCON_HOST", "")
	t.Setenv("RCON_PORT", "")
	t.Setenv("RCON_PASSWORD", "")
	t.Setenv("SERVER_PROPERTIES_PATH", propFile)
	c := NewFromEnv()
	if c.Addr != "mc:25575" || c.Password != "pass-123" || c.propPath != propFile {
		t.Fatalf("NewFromEnv fallback = %+v", c)
	}

	// Explicit env overrides server.properties
	t.Setenv("RCON_HOST", "10.0.0.5")
	t.Setenv("RCON_PORT", "25599")
	t.Setenv("RCON_PASSWORD", "env-secret")
	c2 := NewFromEnv()
	if c2.Addr != "10.0.0.5:25599" || c2.Password != "env-secret" {
		t.Fatalf("NewFromEnv override = %+v", c2)
	}
}

func TestAuthSuccessFailureAndPasswordReload(t *testing.T) {
	srv := startMockRCON(t, "correct-pw", func(conn net.Conn, id int32, cmd string) {
		_ = writeWirePacket(conn, id, 0, "ok:"+cmd)
	})
	srv.sendAck0 = true // Also verify ptype=0 ack before ptype=2 auth response is handled

	// Auth success
	c := &Client{Addr: srv.addr(), Password: "correct-pw"}
	out, err := c.ExecOne("ping")
	if err != nil || out != "ok:ping" {
		t.Fatalf("ExecOne = (%q, %v), want (%q, nil)", out, err, "ok:ping")
	}

	// Wrong password with no propPath -> auth error
	bad := &Client{Addr: srv.addr(), Password: "wrong"}
	if _, err := bad.ExecOne("ping"); err == nil || !strings.Contains(err.Error(), "authentication failed") {
		t.Fatalf("expected auth failure, got %v", err)
	}

	// Password rotation via server.properties reload on auth failure
	propFile := filepath.Join(t.TempDir(), "server.properties")
	if err := os.WriteFile(propFile, []byte("rcon.password=rotated-pw\n"), 0644); err != nil {
		t.Fatal(err)
	}
	srv.setPassword("rotated-pw")
	reloading := &Client{Addr: srv.addr(), Password: "stale-pw", propPath: propFile}
	out, err = reloading.ExecOne("hello")
	if err != nil || out != "ok:hello" {
		t.Fatalf("ExecOne after reload = (%q, %v), want (%q, nil)", out, err, "ok:hello")
	}
	if reloading.Password != "rotated-pw" {
		t.Fatalf("client password not updated: %q", reloading.Password)
	}

	// Lazy password load when Password starts empty
	lazy := &Client{Addr: srv.addr(), propPath: propFile}
	out, err = lazy.ExecOne("lazy")
	if err != nil || out != "ok:lazy" {
		t.Fatalf("lazy ExecOne = (%q, %v), want (%q, nil)", out, err, "ok:lazy")
	}
}

func TestExecBatchExecAndErrors(t *testing.T) {
	// Nil & unconfigured clients
	var nilClient *Client
	if _, err := nilClient.ExecOne("say hi"); err == nil {
		t.Fatal("expected error on nil client")
	}
	emptyPass := &Client{Addr: "127.0.0.1:1"}
	if _, err := emptyPass.ExecOne("say hi"); err == nil {
		t.Fatal("expected error on empty password")
	}

	// Empty batch / map must succeed without dialing
	if res, err := emptyPass.ExecBatch(nil); err != nil || len(res) != 0 {
		t.Fatalf("empty ExecBatch = (%v, %v)", res, err)
	}
	if res, err := emptyPass.Exec(nil); err != nil || len(res) != 0 {
		t.Fatalf("empty Exec = (%v, %v)", res, err)
	}

	// Unreachable address
	unreach := &Client{Addr: "127.0.0.1:1", Password: "pw"}
	if _, err := unreach.ExecOne("say hi"); err == nil {
		t.Fatal("expected dial error on closed port")
	}

	var cmdsSeen []string
	var mu sync.Mutex
	srv := startMockRCON(t, "pw", func(conn net.Conn, id int32, cmd string) {
		mu.Lock()
		cmdsSeen = append(cmdsSeen, cmd)
		mu.Unlock()
		if cmd == "drop" {
			_ = conn.Close()
			return
		}
		if cmd == "badid" {
			_ = writeWirePacket(conn, id+99, 0, "oops")
			return
		}
		_ = writeWirePacket(conn, id, 0, "resp:"+cmd)
	})

	c := &Client{Addr: srv.addr(), Password: "pw"}

	// Sequential ExecBatch on single connection
	res, err := c.ExecBatch([]string{"one", "two", "three"})
	if err != nil {
		t.Fatalf("ExecBatch err: %v", err)
	}
	if len(res) != 3 || res[0] != "resp:one" || res[1] != "resp:two" || res[2] != "resp:three" {
		t.Fatalf("ExecBatch = %v", res)
	}

	// Partial failure preserves earlier outputs
	res, err = c.ExecBatch([]string{"ok1", "drop", "never"})
	if err == nil || !strings.Contains(err.Error(), `rcon cmd[1] "drop"`) {
		t.Fatalf("expected cmd[1] error, got %v", err)
	}
	if res[0] != "resp:ok1" || res[1] != "" || res[2] != "" {
		t.Fatalf("partial ExecBatch out = %v", res)
	}

	// Mismatched response id
	if _, err := c.ExecOne("badid"); err == nil || !strings.Contains(err.Error(), "unexpected rcon response id") {
		t.Fatalf("expected id mismatch error, got %v", err)
	}

	// Named Exec
	named, err := c.Exec(map[string]string{"a": "cmdA", "b": "cmdB"})
	if err != nil {
		t.Fatalf("Exec err: %v", err)
	}
	if named["a"] != "resp:cmdA" || named["b"] != "resp:cmdB" {
		t.Fatalf("Exec map = %v", named)
	}
}

func TestExecRawCommandMultiPacket(t *testing.T) {
	part1 := strings.Repeat("A", 4000)
	part2 := strings.Repeat("B", 250)
	singleLarge := strings.Repeat("C", 3950)

	srv := startMockRCON(t, "pw", func(conn net.Conn, id int32, cmd string) {
		switch cmd {
		case "multi":
			_ = writeWirePacket(conn, id, 0, part1)
			_ = writeWirePacket(conn, id, 0, part2)
		case "singlelarge":
			_ = writeWirePacket(conn, id, 0, singleLarge)
		}
	})

	c := &Client{Addr: srv.addr(), Password: "pw"}

	gotMulti, err := c.ExecOne("multi")
	if err != nil {
		t.Fatalf("multi ExecOne err: %v", err)
	}
	if gotMulti != part1+part2 {
		t.Fatalf("multi len = %d, want %d", len(gotMulti), len(part1)+len(part2))
	}

	start := time.Now()
	gotSingle, err := c.ExecOne("singlelarge")
	if err != nil {
		t.Fatalf("singlelarge ExecOne err: %v", err)
	}
	if gotSingle != singleLarge {
		t.Fatalf("singlelarge len = %d, want %d", len(gotSingle), len(singleLarge))
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("singlelarge took too long: %v", elapsed)
	}
}

func TestParseChestItems(t *testing.T) {
	raw := `285, 65, -480 has the following block data: [` +
		`{Slot: 0b, count: 64, id: "minecraft:sugar_cane"}, ` +
		`{id: "minecraft:sugar_cane", Slot: 1b, count: 16}, ` +
		`{Slot: 2b, count: 1, id: "minecraft:written_book", components: {"minecraft:custom_data": {count: 999, id: "minecraft:bedrock"}, "minecraft:lore": ['{"count": 50, "id": "minecraft:diamond"}']}}, ` +
		`{Slot: 3b, count: 5, id: "minecraft:egg"}` +
		`]`

	total, items := ParseChestItems(raw)
	if total != 86 {
		t.Fatalf("total = %d, want 86", total)
	}
	if items["sugar_cane"] != 80 || items["written_book"] != 1 || items["egg"] != 5 {
		t.Fatalf("items = %v", items)
	}
	if _, leaked := items["bedrock"]; leaked {
		t.Fatalf("nested component id leaked into items: %v", items)
	}

	// Empty or error SNBT
	tot0, items0 := ParseChestItems("The target block is not a block entity")
	if tot0 != 0 || len(items0) != 0 {
		t.Fatalf("non-chest got (%d, %v)", tot0, items0)
	}
}

func TestPollTelemetryParsingAndLastGoodFallback(t *testing.T) {
	var failMode atomic.Bool
	srv := startMockRCON(t, "pw", func(conn net.Conn, id int32, cmd string) {
		if failMode.Load() {
			_ = conn.Close()
			return
		}
		switch cmd {
		case "tick query":
			_ = writeWirePacket(conn, id, 0, "The game is running normally.\nAverage time per tick: 62.5ms (Target: 50.0ms)\nPercentiles: P50: 45.0ms P95: 88.2ms P99: 101.0ms, sample: 100")
		case "time query daytime":
			_ = writeWirePacket(conn, id, 0, "at 12345 tick")
		case "execute if entity @e[type=minecraft:villager]":
			_ = writeWirePacket(conn, id, 0, "Test passed, Count: 7")
		case "execute if entity @e[type=minecraft:iron_golem]":
			_ = writeWirePacket(conn, id, 0, "Test passed, Count: 2")
		case "data get block 285 65 -480 Items":
			_ = writeWirePacket(conn, id, 0, `[{Slot: 0b, count: 32, id: "minecraft:sugar_cane"}]`)
		default:
			_ = writeWirePacket(conn, id, 0, "[]")
		}
	})

	// Initial failure with no cached telemetry returns empty Production slice
	bad := &Client{Addr: "127.0.0.1:1", Password: "pw"}
	empty := bad.PollTelemetry()
	if empty.Production == nil || len(empty.Production) != 0 || empty.TPS != nil {
		t.Fatalf("initial failure telemetry = %+v", empty)
	}

	c := &Client{Addr: srv.addr(), Password: "pw"}
	tel := c.PollTelemetry()
	if tel.UpdatedAt == nil {
		t.Fatal("expected UpdatedAt to be set")
	}
	if tel.MSPT == nil || *tel.MSPT != 62.5 {
		t.Fatalf("MSPT = %v, want 62.5", tel.MSPT)
	}
	if tel.TPS == nil || *tel.TPS != 16.0 {
		t.Fatalf("TPS = %v, want 16.0", tel.TPS)
	}
	if tel.P95MSPT == nil || *tel.P95MSPT != 88.2 {
		t.Fatalf("P95MSPT = %v, want 88.2", tel.P95MSPT)
	}
	if tel.DayTick == nil || *tel.DayTick != 12345 {
		t.Fatalf("DayTick = %v, want 12345", tel.DayTick)
	}
	if tel.Villagers != 7 || tel.IronGolems != 2 {
		t.Fatalf("Villagers=%d IronGolems=%d, want 7, 2", tel.Villagers, tel.IronGolems)
	}
	if len(tel.Production) != len(FarmChests) || tel.Production[0].ID != "sugarcane" || tel.Production[0].Total != 32 {
		t.Fatalf("Production = %+v", tel.Production)
	}

	// Subsequent RCON failure falls back to lastGood
	failMode.Store(true)
	cached := c.PollTelemetry()
	if cached.TPS == nil || *cached.TPS != 16.0 || cached.Villagers != 7 {
		t.Fatalf("expected lastGood fallback, got %+v", cached)
	}
}

func TestPollTelemetryNilClient(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("PollTelemetry panicked on nil Client: %v", r)
		}
	}()
	var nilClient *Client
	tel := nilClient.PollTelemetry()
	if tel.Production == nil || len(tel.Production) != 0 {
		t.Fatalf("expected empty telemetry on nil client, got %+v", tel)
	}
}

func TestPollTelemetryRealMinecraftResponses(t *testing.T) {
	srv := startMockRCON(t, "pw", func(conn net.Conn, id int32, cmd string) {
		switch {
		case cmd == "tick query":
			_ = writeWirePacket(conn, id, 0, "Average time per tick: 12.5ms (Target: 50.0ms)\nPercentiles: P50: 10.0ms P95: 18.0ms P99: 22.0ms, sample: 100")
		case strings.HasPrefix(cmd, "time query"):
			// Vanilla Minecraft outputs "The time is <ticks>"
			_ = writeWirePacket(conn, id, 0, "The time is 6000")
		case cmd == "execute if entity @e[type=minecraft:villager]":
			// Vanilla Minecraft 1.13+ outputs lowercase "count:"
			_ = writeWirePacket(conn, id, 0, "Test passed, count: 5")
		case cmd == "execute if entity @e[type=minecraft:iron_golem]":
			_ = writeWirePacket(conn, id, 0, "Test passed, count: 2")
		default:
			_ = writeWirePacket(conn, id, 0, "[]")
		}
	})

	c := &Client{Addr: srv.addr(), Password: "pw"}
	tel := c.PollTelemetry()
	if tel.TPS == nil || *tel.TPS != 20.0 {
		t.Fatalf("TPS = %v, want 20.0", tel.TPS)
	}
	if tel.DayTick == nil || *tel.DayTick != 6000 {
		t.Errorf("DayTick = %v, want 6000 from vanilla 'The time is 6000'", tel.DayTick)
	}
	if tel.Villagers != 5 {
		t.Errorf("Villagers = %d, want 5 from vanilla 'Test passed, count: 5'", tel.Villagers)
	}
	if tel.IronGolems != 2 {
		t.Errorf("IronGolems = %d, want 2 from vanilla 'Test passed, count: 2'", tel.IronGolems)
	}
}
