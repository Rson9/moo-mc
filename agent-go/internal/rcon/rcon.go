package rcon

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	rconDialTimeout  = 2500 * time.Millisecond
	rconTotalTimeout = 4000 * time.Millisecond
	rconMaxPacketLen = 1 << 20 // 1 MiB safety cap
)

type FarmChest struct {
	ID       string
	Name     string
	Layer    string
	Pos      [3]int
	RconOnly bool
}

// FarmChests matches agent/src/world.js 1:1.
var FarmChests = []FarmChest{
	{ID: "sugarcane", Name: "自动甘蔗机", Layer: "地面西北", Pos: [3]int{285, 65, -480}},
	{ID: "melon", Name: "自动瓜田", Layer: "地面东北", Pos: [3]int{324, 65, -489}},
	{ID: "wool", Name: "自动剪羊毛", Layer: "地面东南", Pos: [3]int{328, 65, -453}},
	{ID: "chicken", Name: "自动烤鸡机", Layer: "红石工业层", Pos: [3]int{322, 27, -456}, RconOnly: true},
}

type ProductionItem struct {
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Layer string         `json:"layer"`
	Pos   [3]int         `json:"pos"`
	Total int            `json:"total"`
	Items map[string]int `json:"items"`
}

type Telemetry struct {
	UpdatedAt  *string          `json:"updatedAt"`
	TPS        *float64         `json:"tps"`
	MSPT       *float64         `json:"mspt"`
	P95MSPT    *float64         `json:"p95Mspt"`
	DayTick    *int             `json:"dayTick"`
	Villagers  int              `json:"villagers"`
	IronGolems int              `json:"ironGolems"`
	Production []ProductionItem `json:"production"`
}

type Client struct {
	Addr     string
	Password string
}

func NewFromEnv() *Client {
	host := os.Getenv("RCON_HOST")
	if host == "" {
		host = "mc"
	}
	port := os.Getenv("RCON_PORT")
	if port == "" {
		port = "25575"
	}
	pass := os.Getenv("RCON_PASSWORD")
	if pass == "" {
		propPath := os.Getenv("SERVER_PROPERTIES_PATH")
		if propPath == "" {
			propPath = "/mc-data/server.properties"
		}
		if raw, err := os.ReadFile(propPath); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.HasPrefix(line, "rcon.password=") {
					pass = strings.TrimSpace(strings.TrimPrefix(line, "rcon.password="))
					break
				}
			}
		}
	}
	return &Client{
		Addr:     fmt.Sprintf("%s:%s", host, port),
		Password: pass,
	}
}

func encodePacket(id, ptype int32, body string) []byte {
	bodyBytes := []byte(body)
	length := int32(4 + 4 + len(bodyBytes) + 2)
	buf := make([]byte, 4+length)
	binary.LittleEndian.PutUint32(buf[0:4], uint32(length))
	binary.LittleEndian.PutUint32(buf[4:8], uint32(id))
	binary.LittleEndian.PutUint32(buf[8:12], uint32(ptype))
	copy(buf[12:12+len(bodyBytes)], bodyBytes)
	// trailing two null bytes are already zeroed by make
	return buf
}

func readPacket(r io.Reader) (id int32, ptype int32, body string, err error) {
	var lenBuf [4]byte
	if _, err = io.ReadFull(r, lenBuf[:]); err != nil {
		return 0, 0, "", err
	}
	length := int32(binary.LittleEndian.Uint32(lenBuf[:]))
	if length < 10 || length > rconMaxPacketLen {
		return 0, 0, "", fmt.Errorf("invalid rcon packet length: %d", length)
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

// Exec executes a batch of RCON commands over a single connection with strict
// dial and total I/O deadlines so it never hangs indefinitely.
func (c *Client) Exec(cmds map[string]string) map[string]string {
	out := make(map[string]string)
	if c == nil || c.Password == "" || len(cmds) == 0 {
		return out
	}

	conn, err := net.DialTimeout("tcp", c.Addr, rconDialTimeout)
	if err != nil {
		return out
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(rconTotalTimeout))

	// Authenticate (packet type 3)
	if _, err := conn.Write(encodePacket(1, 3, c.Password)); err != nil {
		return out
	}
	authed := false
	for !authed {
		id, ptype, _, err := readPacket(conn)
		if err != nil {
			return out
		}
		if ptype == 2 {
			if id == -1 {
				return out
			}
			authed = true
		}
	}

	// Execute commands sequentially on the same connection so single-threaded MC RCON never drops/merges responses.
	var seq int32 = 10
	for k, cmd := range cmds {
		if _, err := conn.Write(encodePacket(seq, 2, cmd)); err != nil {
			return out
		}
		id, _, body, err := readPacket(conn)
		if err != nil {
			return out
		}
		if id == seq {
			out[k] = body
		}
		seq++
	}
	return out
}

func (c *Client) ExecOne(cmd string) string {
	res := c.Exec(map[string]string{"one": cmd})
	return res["one"]
}

// ExecBatch executes an ordered slice of RCON commands sequentially on a single connection.
func (c *Client) ExecBatch(cmds []string) []string {
	out := make([]string, len(cmds))
	if c == nil || c.Password == "" || len(cmds) == 0 {
		return out
	}

	conn, err := net.DialTimeout("tcp", c.Addr, rconDialTimeout)
	if err != nil {
		return out
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(rconTotalTimeout))

	if _, err := conn.Write(encodePacket(1, 3, c.Password)); err != nil {
		return out
	}
	authed := false
	for !authed {
		id, ptype, _, err := readPacket(conn)
		if err != nil {
			return out
		}
		if ptype == 2 {
			if id == -1 {
				return out
			}
			authed = true
		}
	}

	var seq int32 = 10
	for i, cmd := range cmds {
		if _, err := conn.Write(encodePacket(seq, 2, cmd)); err != nil {
			return out
		}
		id, _, body, err := readPacket(conn)
		if err != nil {
			return out
		}
		if id == seq {
			out[i] = body
		}
		seq++
	}
	return out
}

var (
	reAvg   = regexp.MustCompile(`Average time per tick:\s*([\d.]+)ms`)
	reP95   = regexp.MustCompile(`P95:\s*([\d.]+)ms`)
	reDay   = regexp.MustCompile(`at\s+(\d+)\s+tick`)
	reCount = regexp.MustCompile(`Count:\s*(\d+)`)
	reItem  = regexp.MustCompile(`count:\s*(\d+)[^}]*id:\s*"minecraft:([^"]+)"`)
)

// ParseChestItems parses SNBT `data get block ... Items` output into total count and item map.
func ParseChestItems(raw string) (int, map[string]int) {
	items := make(map[string]int)
	total := 0
	for _, m := range reItem.FindAllStringSubmatch(raw, -1) {
		cnt, _ := strconv.Atoi(m[1])
		items[m[2]] += cnt
		total += cnt
	}
	return total, items
}

func (c *Client) PollTelemetry() Telemetry {
	cmds := map[string]string{
		"tick":      "tick query",
		"day":       "time query day",
		"villagers": "execute if entity @e[type=minecraft:villager]",
		"golems":    "execute if entity @e[type=minecraft:iron_golem]",
	}
	for _, fc := range FarmChests {
		cmds["chest_"+fc.ID] = fmt.Sprintf("data get block %d %d %d Items", fc.Pos[0], fc.Pos[1], fc.Pos[2])
	}
	res := c.Exec(cmds)

	now := time.Now().UTC().Format(time.RFC3339)
	t := Telemetry{
		UpdatedAt:  &now,
		Production: make([]ProductionItem, 0, len(FarmChests)),
	}

	if m := reAvg.FindStringSubmatch(res["tick"]); len(m) == 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			t.MSPT = &v
			tps := math.Min(20.0, math.Round((1000.0/math.Max(50.0, v))*10)/10)
			t.TPS = &tps
		}
	}
	if m := reP95.FindStringSubmatch(res["tick"]); len(m) == 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			t.P95MSPT = &v
		}
	}
	if m := reDay.FindStringSubmatch(res["day"]); len(m) == 2 {
		if v, err := strconv.Atoi(m[1]); err == nil {
			t.DayTick = &v
		}
	}
	if m := reCount.FindStringSubmatch(res["villagers"]); len(m) == 2 {
		t.Villagers, _ = strconv.Atoi(m[1])
	}
	if m := reCount.FindStringSubmatch(res["golems"]); len(m) == 2 {
		t.IronGolems, _ = strconv.Atoi(m[1])
	}

	for _, fc := range FarmChests {
		total, items := ParseChestItems(res["chest_"+fc.ID])
		t.Production = append(t.Production, ProductionItem{
			ID:    fc.ID,
			Name:  fc.Name,
			Layer: fc.Layer,
			Pos:   fc.Pos,
			Total: total,
			Items: items,
		})
	}
	return t
}
