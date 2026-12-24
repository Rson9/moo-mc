package proto

import (
	"bytes"
	"context"
	"crypto/md5"
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Tnze/go-mc/nbt"
	mcnet "github.com/Tnze/go-mc/net"
	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/google/uuid"
)

type PlayerPos struct {
	X, Y, Z    float64
	DX, DY, DZ float64
	Yaw, Pitch float32
	Flags      int32
}

type HealthState struct {
	Health     float32
	Food       int32
	Saturation float32
}

type Handlers struct {
	OnLogin          func(entityID int32)
	OnPlayerPosition func(pos PlayerPos)
	OnHealth         func(h HealthState)
	OnSystemChat     func(msg string, overlay bool)
	OnRawPacket      func(p pk.Packet)
}

type Client struct {
	conn     *mcnet.Conn
	writeMu  sync.Mutex
	Username string
	UUID     uuid.UUID
	Handlers Handlers
	Debug    bool

	playerLoadedSent bool
	curX, curY, curZ float64
	curYaw, curPitch float32
}

func OfflineUUID(username string) uuid.UUID {
	sum := md5.Sum([]byte("OfflinePlayer:" + username))
	sum[6] = (sum[6] & 0x0f) | 0x30
	sum[8] = (sum[8] & 0x3f) | 0x80
	u, _ := uuid.FromBytes(sum[:])
	return u
}

func DialAndJoin(ctx context.Context, addr, username string, handlers Handlers, debug bool) (*Client, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
		portStr = "25565"
		addr = net.JoinHostPort(host, portStr)
	}
	portNum, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, fmt.Errorf("invalid port %q: %w", portStr, err)
	}

	conn, err := mcnet.DialMCTimeout(addr, 15*time.Second)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", addr, err)
	}

	c := &Client{
		conn:     conn,
		Username: username,
		UUID:     OfflineUUID(username),
		Handlers: handlers,
		Debug:    debug,
	}

	if err := c.handshakeAndLogin(host, uint16(portNum)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := c.configure(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) Close() error {
	return c.conn.Close()
}

func (c *Client) WritePacket(p pk.Packet) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.conn.WritePacket(p)
}

func (c *Client) handshakeAndLogin(host string, port uint16) error {
	// 1. Handshake (intent = 2 for Login)
	if err := c.WritePacket(pk.Marshal(
		C2SHandshakeIntention,
		pk.VarInt(ProtocolVersion),
		pk.String(host),
		pk.UnsignedShort(port),
		pk.VarInt(2),
	)); err != nil {
		return fmt.Errorf("send handshake: %w", err)
	}

	// 2. Login Hello
	if err := c.WritePacket(pk.Marshal(
		C2SLoginHello,
		pk.String(c.Username),
		pk.UUID(c.UUID),
	)); err != nil {
		return fmt.Errorf("send login hello: %w", err)
	}

	// 3. Login loop
	var p pk.Packet
	pendingThreshold := -1
	for {
		if err := c.conn.ReadPacket(&p); err != nil {
			return fmt.Errorf("login read: %w", err)
		}
		if c.Debug {
			log.Printf("[LOGIN S2C] 0x%02X (%s) len=%d", p.ID, S2CLoginNames[p.ID], len(p.Data))
		}
		switch p.ID {
		case S2CLoginSetupCompression:
			var threshold pk.VarInt
			if err := p.Scan(&threshold); err != nil {
				return fmt.Errorf("scan compression: %w", err)
			}
			// In MC 26.4+, compression is staged here and activated on apply_options.
			pendingThreshold = int(threshold)
			if c.Debug {
				log.Printf("[LOGIN] staged compression threshold=%d", pendingThreshold)
			}

		case S2CLoginLoginDisconnect:
			var reason pk.String
			_ = p.Scan(&reason)
			return fmt.Errorf("login disconnect: %s", reason)

		case S2CLoginKey:
			return fmt.Errorf("server requested online-mode encryption (check EasyAuth/offline account)")

		case S2CLoginCustomQuery:
			var msgID pk.VarInt
			if err := p.Scan(&msgID); err != nil {
				return fmt.Errorf("scan custom query: %w", err)
			}
			if err := c.WritePacket(pk.Marshal(C2SLoginCustomQueryAnswer, msgID, pk.Boolean(false))); err != nil {
				return fmt.Errorf("send custom query answer: %w", err)
			}

		case S2CLoginApplyOptions:
			if err := c.WritePacket(pk.Marshal(C2SLoginOptionsApplied)); err != nil {
				return fmt.Errorf("send options applied: %w", err)
			}
			if pendingThreshold >= 0 {
				c.conn.SetThreshold(pendingThreshold)
				if c.Debug {
					log.Printf("[LOGIN] applied compression threshold=%d", pendingThreshold)
				}
				pendingThreshold = -1
			}

		case S2CLoginLoginFinished:
			var u pk.UUID
			var name pk.String
			_ = p.Scan(&u, &name)
			if name != "" {
				c.Username = string(name)
			}
			c.UUID = uuid.UUID(u)
			if err := c.WritePacket(pk.Marshal(C2SLoginLoginAcknowledged)); err != nil {
				return fmt.Errorf("send login ack: %w", err)
			}
			if pendingThreshold >= 0 {
				c.conn.SetThreshold(pendingThreshold)
				if c.Debug {
					log.Printf("[LOGIN] applied compression threshold=%d after login_ack", pendingThreshold)
				}
				pendingThreshold = -1
			}
			if c.Debug {
				log.Printf("[LOGIN] finished as %s (%s)", c.Username, c.UUID)
			}
			return nil
		}
	}
}

func (c *Client) configure() error {
	// Send Client Information (1.21.2+ includes particle status VarInt at end)
	if err := c.WritePacket(pk.Marshal(
		C2SConfigurationClientInformation,
		pk.String("zh_cn"),
		pk.Byte(8),          // view distance
		pk.VarInt(0),        // chat mode: enabled
		pk.Boolean(true),    // chat colors
		pk.UnsignedByte(127), // displayed skin parts
		pk.VarInt(1),        // main hand: right
		pk.Boolean(false),   // enable text filtering
		pk.Boolean(true),    // allow server listings
		pk.VarInt(0),        // particle status: all
	)); err != nil {
		return fmt.Errorf("send client_information: %w", err)
	}

	var p pk.Packet
	for {
		if err := c.conn.ReadPacket(&p); err != nil {
			return fmt.Errorf("config read: %w", err)
		}
		if c.Debug && p.ID != S2CConfigurationRegistryData && p.ID != S2CConfigurationUpdateTags {
			log.Printf("[CONFIG S2C] 0x%02X (%s) len=%d", p.ID, S2CConfigurationNames[p.ID], len(p.Data))
		}
		switch p.ID {
		case S2CConfigurationKeepAlive:
			var id pk.Long
			if err := p.Scan(&id); err == nil {
				_ = c.WritePacket(pk.Marshal(C2SConfigurationKeepAlive, id))
			}

		case S2CConfigurationPing:
			var id pk.Int
			if err := p.Scan(&id); err == nil {
				_ = c.WritePacket(pk.Marshal(C2SConfigurationPong, id))
			}

		case S2CConfigurationSelectKnownPacks:
			// Reply with 0 known packs so server sends all needed data without mismatch.
			if err := c.WritePacket(pk.Marshal(C2SConfigurationSelectKnownPacks, pk.VarInt(0))); err != nil {
				return fmt.Errorf("send select_known_packs: %w", err)
			}

		case S2CConfigurationResourcePackPush:
			var packID pk.UUID
			if err := p.Scan(&packID); err == nil {
				// 1 = DECLINED
				_ = c.WritePacket(pk.Marshal(C2SConfigurationResourcePack, packID, pk.VarInt(1)))
			}

		case S2CConfigurationCodeOfConduct:
			_ = c.WritePacket(pk.Marshal(C2SConfigurationAcceptCodeOfConduct))

		case S2CConfigurationDisconnect:
			return fmt.Errorf("config disconnect: %s", decodeTextComponent(p.Data))

		case S2CConfigurationFinishConfiguration:
			if err := c.WritePacket(pk.Marshal(C2SConfigurationFinishConfiguration)); err != nil {
				return fmt.Errorf("send finish_configuration: %w", err)
			}
			if c.Debug {
				log.Printf("[CONFIG] finished -> entering PLAY")
			}
			return nil
		}
	}
}

func (c *Client) RunPlay(ctx context.Context) error {
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = c.conn.Close()
		case <-done:
		}
	}()

	var p pk.Packet
	for {
		if err := c.conn.ReadPacket(&p); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("play read: %w", err)
		}

		switch p.ID {
		case S2CPlayKeepAlive:
			var id pk.Long
			if err := p.Scan(&id); err == nil {
				_ = c.WritePacket(pk.Marshal(C2SPlayKeepAlive, id))
			}

		case S2CPlayPing:
			var id pk.Int
			if err := p.Scan(&id); err == nil {
				_ = c.WritePacket(pk.Marshal(C2SPlayPong, id))
			}

		case S2CPlayChunkBatchFinished:
			_ = c.WritePacket(pk.Marshal(C2SPlayChunkBatchReceived, pk.Float(20.0)))

		case S2CPlayLogin:
			var entityID pk.Int
			if err := p.Scan(&entityID); err == nil && c.Handlers.OnLogin != nil {
				c.Handlers.OnLogin(int32(entityID))
			}

		case S2CPlayPlayerPosition:
			var (
				tpID       pk.VarInt
				x, y, z    pk.Double
				dx, dy, dz pk.Double
				yaw, pitch pk.Float
				flags      pk.Int
			)
			if err := p.Scan(&tpID, &x, &y, &z, &dx, &dy, &dz, &yaw, &pitch, &flags); err == nil {
				f := int32(flags)
				nx, ny, nz := float64(x), float64(y), float64(z)
				nyaw, npitch := float32(yaw), float32(pitch)
				if f&0x01 != 0 {
					nx += c.curX
				}
				if f&0x02 != 0 {
					ny += c.curY
				}
				if f&0x04 != 0 {
					nz += c.curZ
				}
				if f&0x08 != 0 {
					nyaw += c.curYaw
				}
				if f&0x10 != 0 {
					npitch += c.curPitch
				}
				c.curX, c.curY, c.curZ = nx, ny, nz
				c.curYaw, c.curPitch = nyaw, npitch

				// MC 26.4.1 ServerboundAcceptTeleportationPacket: (id, x, y, z, yRot, xRot)
				if c.Debug {
					log.Printf("[TP S2C->C2S] id=%d raw=(%.2f,%.2f,%.2f yaw=%.2f pit=%.2f flags=%d) -> abs=(%.2f,%.2f,%.2f yaw=%.2f pit=%.2f)",
						tpID, x, y, z, yaw, pitch, f, nx, ny, nz, nyaw, npitch)
				}
				_ = c.WritePacket(pk.Marshal(
					C2SPlayAcceptTeleportation,
					tpID,
					pk.Double(nx), pk.Double(ny), pk.Double(nz),
					pk.Float(nyaw), pk.Float(npitch),
				))
				if !c.playerLoadedSent {
					c.playerLoadedSent = true
					_ = c.WritePacket(pk.Marshal(C2SPlayPlayerLoaded))
				}
				if c.Handlers.OnPlayerPosition != nil {
					c.Handlers.OnPlayerPosition(PlayerPos{
						X: nx, Y: ny, Z: nz,
						DX: float64(dx), DY: float64(dy), DZ: float64(dz),
						Yaw: nyaw, Pitch: npitch,
						Flags: f,
					})
				}
			}

		case S2CPlaySetHealth:
			var (
				health pk.Float
				food   pk.VarInt
				sat    pk.Float
			)
			if err := p.Scan(&health, &food, &sat); err == nil && c.Handlers.OnHealth != nil {
				c.Handlers.OnHealth(HealthState{
					Health:     float32(health),
					Food:       int32(food),
					Saturation: float32(sat),
				})
			}

		case S2CPlaySystemChat:
			msg, overlay := decodeSystemChat(p.Data)
			if c.Handlers.OnSystemChat != nil {
				c.Handlers.OnSystemChat(msg, overlay)
			}

		case S2CPlayDisconnect:
			return fmt.Errorf("play disconnect: %s", decodeTextComponent(p.Data))
		}

		if c.Handlers.OnRawPacket != nil {
			c.Handlers.OnRawPacket(p)
		}
	}
}

func (c *Client) SendCommand(cmd string) error {
	cmd = strings.TrimPrefix(strings.TrimSpace(cmd), "/")
	return c.WritePacket(pk.Marshal(C2SPlayChatCommand, pk.String(cmd)))
}

func (c *Client) SendChat(msg string) error {
	if strings.HasPrefix(msg, "/") {
		return c.SendCommand(msg)
	}
	// C2SPlayChat (1.21.5+): message(String), timestamp(Long), salt(Long), hasSignature(Bool=false),
	// messageCount(VarInt=0), acknowledged(FixedBitSet 20 bits = 3 bytes), checksum(Byte=0)
	return c.WritePacket(pk.Marshal(
		C2SPlayChat,
		pk.String(msg),
		pk.Long(time.Now().UnixMilli()),
		pk.Long(0),
		pk.Boolean(false),
		pk.VarInt(0),
		pk.Byte(0), pk.Byte(0), pk.Byte(0),
		pk.Byte(0),
	))
}

func decodeTextComponent(data []byte) string {
	r := bytes.NewReader(data)
	s, err := readNBTText(r)
	if err == nil && s != "" {
		return s
	}
	return fmt.Sprintf("<raw:%x>", data[:min(len(data), 64)])
}

func decodeSystemChat(data []byte) (string, bool) {
	r := bytes.NewReader(data)
	s, err := readNBTText(r)
	if err != nil {
		return fmt.Sprintf("<nbt-err:%v>", err), false
	}
	var overlay pk.Boolean
	_, _ = overlay.ReadFrom(r)
	return strings.TrimSpace(s), bool(overlay)
}

func readNBTText(r io.Reader) (string, error) {
	dec := nbt.NewDecoder(r)
	dec.NetworkFormat(true)
	var v any
	if _, err := dec.Decode(&v); err != nil {
		return "", err
	}
	var b strings.Builder
	extractNBTText(&b, v)
	return strings.TrimSpace(b.String()), nil
}

func extractNBTText(b *strings.Builder, v any) {
	switch x := v.(type) {
	case string:
		b.WriteString(x)
	case []any:
		for _, el := range x {
			extractNBTText(b, el)
		}
	case map[string]any:
		if t, ok := x["text"]; ok {
			extractNBTText(b, t)
		}
		if tr, ok := x["translate"].(string); ok {
			if with, ok := x["with"]; ok {
				b.WriteString(tr)
				b.WriteString("(")
				extractNBTText(b, with)
				b.WriteString(")")
			} else {
				b.WriteString(tr)
			}
		}
		if extra, ok := x["extra"]; ok {
			extractNBTText(b, extra)
		}
	case int8, int16, int32, int64, float32, float64:
		fmt.Fprintf(b, "%v", x)
	}
}

var _ io.Reader = (*bytes.Reader)(nil)
