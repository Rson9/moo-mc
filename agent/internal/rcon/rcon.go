package rcon

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	rconDialTimeout  = 2500 * time.Millisecond
	rconBaseTimeout  = 4000 * time.Millisecond
	rconPerCmdBudget = 400 * time.Millisecond
	rconMaxTimeout   = 15000 * time.Millisecond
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

	mu       sync.Mutex
	propPath string
	lastGood *Telemetry
}

func readRconPassword(propPath string) string {
	if propPath == "" {
		return ""
	}
	raw, err := os.ReadFile(propPath)
	if err != nil {
		return ""
	}
	enabled := false
	hasEnabledFlag := false
	pass := ""
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "enable-rcon=") {
			hasEnabledFlag = true
			enabled = strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(line, "enable-rcon=")), "true")
		} else if strings.HasPrefix(line, "rcon.password=") {
			pass = strings.TrimSpace(strings.TrimPrefix(line, "rcon.password="))
		}
	}
	if hasEnabledFlag && !enabled {
		return ""
	}
	return pass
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
	propPath := os.Getenv("SERVER_PROPERTIES_PATH")
	if propPath == "" {
		propPath = "/mc-data/server.properties"
	}
	pass := os.Getenv("RCON_PASSWORD")
	if pass == "" {
		pass = readRconPassword(propPath)
	}
	return &Client{
		Addr:     fmt.Sprintf("%s:%s", host, port),
		Password: pass,
		propPath: propPath,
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

// execRawCommand sends one command and reads its response.
// Vanilla MC RconClient.java reads one TCP buffer per loop and drops pipelined packets,
// so we never pipeline a sentinel. Instead, if the first chunk is near the 4096-byte
// split boundary (>= 3900 bytes), we drain any immediate continuation chunks with a short deadline.
func execRawCommand(conn net.Conn, seq int32, cmd string, overallDeadline time.Time) (string, error) {
	if _, err := conn.Write(encodePacket(seq, 2, cmd)); err != nil {
		return "", err
	}
	id, _, body, err := readPacket(conn)
	if err != nil {
		return "", err
	}
	if id != seq {
		return "", fmt.Errorf("unexpected rcon response id %d (want %d)", id, seq)
	}
	if len(body) < 3900 {
		return body, nil
	}

	var sb strings.Builder
	sb.WriteString(body)
	for len(body) >= 3900 {
		shortDeadline := time.Now().Add(80 * time.Millisecond)
		if overallDeadline.Before(shortDeadline) {
			shortDeadline = overallDeadline
		}
		_ = conn.SetReadDeadline(shortDeadline)
		nid, _, chunk, rerr := readPacket(conn)
		_ = conn.SetDeadline(overallDeadline)
		if rerr != nil {
			if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
				break
			}
			return sb.String(), rerr
		}
		if nid == seq {
			sb.WriteString(chunk)
		}
		body = chunk
	}
	return sb.String(), nil
}

func (c *Client) dialAndAuth(cmdCount int) (net.Conn, time.Time, error) {
	if c == nil {
		return nil, time.Time{}, errors.New("rcon not configured")
	}
	for attempt := 0; attempt < 2; attempt++ {
		c.mu.Lock()
		pass := c.Password
		if pass == "" && c.propPath != "" {
			pass = readRconPassword(c.propPath)
			c.Password = pass
		}
		c.mu.Unlock()
		if pass == "" {
			return nil, time.Time{}, errors.New("rcon not configured")
		}

		conn, err := net.DialTimeout("tcp", c.Addr, rconDialTimeout)
		if err != nil {
			return nil, time.Time{}, err
		}
		timeout := rconBaseTimeout + time.Duration(cmdCount)*rconPerCmdBudget
		if timeout > rconMaxTimeout {
			timeout = rconMaxTimeout
		}
		deadline := time.Now().Add(timeout)
		_ = conn.SetDeadline(deadline)

		if _, err := conn.Write(encodePacket(1, 3, pass)); err != nil {
			_ = conn.Close()
			return nil, time.Time{}, err
		}
		authFailed := false
		for {
			id, ptype, _, err := readPacket(conn)
			if err != nil {
				_ = conn.Close()
				return nil, time.Time{}, err
			}
			if ptype == 2 {
				if id == -1 {
					_ = conn.Close()
					authFailed = true
					break
				}
				return conn, deadline, nil
			}
		}
		if authFailed && attempt == 0 && c.propPath != "" {
			if fresh := readRconPassword(c.propPath); fresh != "" && fresh != pass {
				c.mu.Lock()
				c.Password = fresh
				c.mu.Unlock()
				continue
			}
		}
		return nil, time.Time{}, errors.New("rcon authentication failed")
	}
	return nil, time.Time{}, errors.New("rcon authentication failed")
}

// ExecBatch executes an ordered slice of RCON commands sequentially on a single connection.
// Returns the per-command outputs (for all commands that completed) and any error encountered.
func (c *Client) ExecBatch(cmds []string) ([]string, error) {
	out := make([]string, len(cmds))
	if len(cmds) == 0 {
		return out, nil
	}
	conn, deadline, err := c.dialAndAuth(len(cmds))
	if err != nil {
		return out, err
	}
	defer conn.Close()

	var seq int32 = 10
	for i, cmd := range cmds {
		body, err := execRawCommand(conn, seq, cmd, deadline)
		if err != nil {
			return out, fmt.Errorf("rcon cmd[%d] %q: %w", i, cmd, err)
		}
		out[i] = body
		seq++
	}
	return out, nil
}

// Exec executes a named map of RCON commands on a single connection.
func (c *Client) Exec(cmds map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(cmds))
	if len(cmds) == 0 {
		return out, nil
	}
	keys := make([]string, 0, len(cmds))
	list := make([]string, 0, len(cmds))
	for k, cmd := range cmds {
		keys = append(keys, k)
		list = append(list, cmd)
	}
	res, err := c.ExecBatch(list)
	for i, k := range keys {
		out[k] = res[i]
	}
	return out, err
}

func (c *Client) ExecOne(cmd string) (string, error) {
	res, err := c.ExecBatch([]string{cmd})
	if err != nil {
		return "", err
	}
	return res[0], nil
}

var (
	reAvg        = regexp.MustCompile(`Average time per tick:\s*([\d.]+)ms`)
	reP95        = regexp.MustCompile(`P95:\s*([\d.]+)ms`)
	reDay        = regexp.MustCompile(`(?i)(?:the time is|at)\s+(\d+)`)
	reCount      = regexp.MustCompile(`(?i)count:\s*(\d+)`)
	reTopCount   = regexp.MustCompile(`count:\s*(\d+)`)
	reTopID      = regexp.MustCompile(`id:\s*"minecraft:([^"]+)"`)
)

// ParseChestItems parses SNBT `data get block ... Items` output into total count and item map,
// safely ignoring nested `components:{...}` compounds and arbitrary key ordering.
func ParseChestItems(raw string) (int, map[string]int) {
	items := make(map[string]int)
	total := 0
	depth := 0
	start := -1
	inStr := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == '"' && (i == 0 || raw[i-1] != '\\') {
			inStr = !inStr
			continue
		}
		if inStr {
			continue
		}
		if c == '{' {
			if depth == 0 {
				start = i
			}
			depth++
		} else if c == '}' {
			depth--
			if depth == 0 && start >= 0 {
				obj := raw[start : i+1]
				start = -1
				top := stripNested(obj)
				mc := reTopCount.FindStringSubmatch(top)
				mi := reTopID.FindStringSubmatch(top)
				if len(mc) >= 2 && len(mi) >= 2 {
					cnt, _ := strconv.Atoi(mc[1])
					items[mi[1]] += cnt
					total += cnt
				}
			}
		}
	}
	return total, items
}

func stripNested(obj string) string {
	var b strings.Builder
	b.Grow(len(obj))
	depth := 0
	inStr := false
	for i := 0; i < len(obj); i++ {
		c := obj[i]
		if c == '"' && (i == 0 || obj[i-1] != '\\') {
			inStr = !inStr
			if depth <= 1 {
				b.WriteByte(c)
			}
			continue
		}
		if inStr {
			if depth <= 1 {
				b.WriteByte(c)
			}
			continue
		}
		if c == '{' || c == '[' {
			depth++
			if depth <= 1 {
				b.WriteByte(c)
			}
		} else if c == '}' || c == ']' {
			if depth <= 1 {
				b.WriteByte(c)
			}
			if depth > 0 {
				depth--
			}
		} else if depth <= 1 {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func (c *Client) PollTelemetry() Telemetry {
	if c == nil {
		return Telemetry{Production: []ProductionItem{}}
	}
	cmds := map[string]string{
		"tick":      "tick query",
		"day":       "time query daytime",
		"villagers": "execute if entity @e[type=minecraft:villager]",
		"golems":    "execute if entity @e[type=minecraft:iron_golem]",
	}
	for _, fc := range FarmChests {
		cmds["chest_"+fc.ID] = fmt.Sprintf("data get block %d %d %d Items", fc.Pos[0], fc.Pos[1], fc.Pos[2])
	}
	res, err := c.Exec(cmds)
	if err != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.lastGood != nil {
			return *c.lastGood
		}
		return Telemetry{Production: []ProductionItem{}}
	}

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
	c.mu.Lock()
	cp := t
	c.lastGood = &cp
	c.mu.Unlock()
	return t
}
