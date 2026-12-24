package rcon

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	mcnet "github.com/Tnze/go-mc/net"
)

type FarmChest struct {
	ID    string
	Name  string
	Layer string
	Pos   [3]int
}

var FarmChests = []FarmChest{
	{ID: "iron", Name: "铁傀儡塔产箱", Layer: "红石层", Pos: [3]int{306, 51, -468}},
	{ID: "sugar", Name: "甘蔗农场产箱", Layer: "红石层", Pos: [3]int{289, 49, -460}},
	{ID: "melon", Name: "西瓜南瓜产箱", Layer: "红石层", Pos: [3]int{321, 49, -460}},
	{ID: "bamboo", Name: "竹子农场产箱", Layer: "红石层", Pos: [3]int{289, 49, -478}},
	{ID: "cactus", Name: "仙人掌产箱", Layer: "红石层", Pos: [3]int{321, 49, -478}},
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

func (c *Client) Exec(cmds map[string]string) map[string]string {
	out := make(map[string]string)
	if c == nil || c.Password == "" {
		return out
	}
	conn, err := mcnet.DialRCON(c.Addr, c.Password)
	if err != nil {
		return out
	}
	defer conn.Close()

	for k, cmd := range cmds {
		if err := conn.Cmd(cmd); err != nil {
			continue
		}
		resp, err := conn.Resp()
		if err == nil {
			out[k] = resp
		}
	}
	return out
}

func (c *Client) ExecOne(cmd string) string {
	res := c.Exec(map[string]string{"one": cmd})
	return res["one"]
}

var (
	reAvg   = regexp.MustCompile(`Average time per tick:\s*([\d.]+)ms`)
	reP95   = regexp.MustCompile(`P95:\s*([\d.]+)ms`)
	reDay   = regexp.MustCompile(`at\s+(\d+)\s+tick`)
	reCount = regexp.MustCompile(`Count:\s*(\d+)`)
	reItem  = regexp.MustCompile(`count:\s*(\d+)[^}]*id:\s*"minecraft:([^"]+)"`)
)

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
		items := make(map[string]int)
		total := 0
		for _, m := range reItem.FindAllStringSubmatch(res["chest_"+fc.ID], -1) {
			cnt, _ := strconv.Atoi(m[1])
			items[m[2]] += cnt
			total += cnt
		}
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
