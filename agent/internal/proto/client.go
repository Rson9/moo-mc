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

var (
	dynEnchantMu    sync.RWMutex
	dynEnchantNames []string
)

// SetDynamicEnchantmentRegistry stores the server-authoritative minecraft:enchantment ID -> name table
// received in S2CConfigurationRegistryData during the Configuration phase.
func SetDynamicEnchantmentRegistry(names []string) {
	cp := make([]string, len(names))
	copy(cp, names)
	dynEnchantMu.Lock()
	dynEnchantNames = cp
	dynEnchantMu.Unlock()
}

// EnchantmentNameByID returns the enchantment name for the dynamic protocol ID sent on the wire.
func EnchantmentNameByID(id int32) string {
	dynEnchantMu.RLock()
	defer dynEnchantMu.RUnlock()
	if id < 0 || int(id) >= len(dynEnchantNames) {
		return ""
	}
	return dynEnchantNames[id]
}

func parseConfigRegistryData(data []byte) {
	r := bytes.NewReader(data)
	var regID pk.Identifier
	if _, err := regID.ReadFrom(r); err != nil {
		return
	}
	if strings.TrimPrefix(string(regID), "minecraft:") != "enchantment" {
		return
	}
	var cnt pk.VarInt
	if _, err := cnt.ReadFrom(r); err != nil || cnt < 0 || cnt > 512 {
		return
	}
	names := make([]string, 0, int(cnt))
	for i := 0; i < int(cnt); i++ {
		var entryID pk.Identifier
		if _, err := entryID.ReadFrom(r); err != nil {
			return
		}
		var hasData pk.Boolean
		if _, err := hasData.ReadFrom(r); err != nil {
			return
		}
		if hasData {
			dec := nbt.NewDecoder(r)
			dec.NetworkFormat(true)
			var dummy any
			if _, err := dec.Decode(&dummy); err != nil {
				return
			}
		}
		names = append(names, strings.TrimPrefix(string(entryID), "minecraft:"))
	}
	SetDynamicEnchantmentRegistry(names)
}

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
	GetLivePos       func() (x, y, z float64, yaw, pitch float32)
	OnHealth         func(h HealthState)
	OnCombatKill     func(deathMsg string)
	OnWinGame        func()
	OnSystemChat     func(msg string, overlay bool)
	OnPlayerChat     func(sender, msg string)
	OnRawPacket      func(p pk.Packet)
}

type Client struct {
	conn        *mcnet.Conn
	writeMu     sync.Mutex
	Username    string
	UUID        uuid.UUID
	Handlers    Handlers
	Debug       bool
	playerNames map[uuid.UUID]string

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
		conn:        conn,
		Username:    username,
		UUID:        OfflineUUID(username),
		Handlers:    handlers,
		Debug:       debug,
		playerNames: make(map[uuid.UUID]string),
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
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

func (c *Client) WritePacket(p pk.Packet) error {
	if c == nil || c.conn == nil {
		return fmt.Errorf("client not connected")
	}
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
			var opts pk.Byte
			if err := p.Scan(&opts); err != nil {
				return fmt.Errorf("scan apply_options: %w", err)
			}
			if err := c.WritePacket(pk.Marshal(C2SLoginOptionsApplied)); err != nil {
				return fmt.Errorf("send options applied: %w", err)
			}
			if opts&0x02 != 0 && pendingThreshold >= 0 { // ConnectionOptionsPacket.FLAG_COMPRESSION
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
			var opts byte
			if len(p.Data) > 0 {
				opts = p.Data[len(p.Data)-1]
			}
			if name != "" {
				c.Username = string(name)
			}
			c.UUID = uuid.UUID(u)
			if err := c.WritePacket(pk.Marshal(C2SLoginLoginAcknowledged)); err != nil {
				return fmt.Errorf("send login ack: %w", err)
			}
			if opts&0x02 != 0 && pendingThreshold >= 0 {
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
		pk.Byte(6),           // view distance (6 chunks = 96 blocks radius, halves chunk RAM)
		pk.VarInt(0),         // chat mode: enabled
		pk.Boolean(true),     // chat colors
		pk.UnsignedByte(127), // displayed skin parts
		pk.VarInt(1),         // main hand: right
		pk.Boolean(false),    // enable text filtering
		pk.Boolean(true),     // allow server listings
		pk.VarInt(0),         // particle status: all
	)); err != nil {
		return fmt.Errorf("send client_information: %w", err)
	}

	var p pk.Packet
	for {
		_ = c.conn.Socket.SetReadDeadline(time.Now().Add(45 * time.Second))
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

		case S2CConfigurationRegistryData:
			parseConfigRegistryData(p.Data)

		case S2CConfigurationSelectKnownPacks:
			// Reply with 0 known packs so server sends all needed data without mismatch.
			if err := c.WritePacket(pk.Marshal(C2SConfigurationSelectKnownPacks, pk.VarInt(0))); err != nil {
				return fmt.Errorf("send select_known_packs: %w", err)
			}

		case S2CConfigurationResourcePackPush:
			var (
				packID   pk.UUID
				url      pk.String
				hash     pk.String
				required pk.Boolean
			)
			if err := p.Scan(&packID, &url, &hash, &required); err == nil {
				if bool(required) {
					_ = c.WritePacket(pk.Marshal(C2SConfigurationResourcePack, packID, pk.VarInt(3))) // ACCEPTED
					_ = c.WritePacket(pk.Marshal(C2SConfigurationResourcePack, packID, pk.VarInt(0))) // SUCCESSFULLY_LOADED
				} else {
					_ = c.WritePacket(pk.Marshal(C2SConfigurationResourcePack, packID, pk.VarInt(1))) // DECLINED
				}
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
		_ = c.conn.Socket.SetReadDeadline(time.Now().Add(45 * time.Second))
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
			c.playerLoadedSent = false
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
				baseX, baseY, baseZ := c.curX, c.curY, c.curZ
				baseYaw, basePitch := c.curYaw, c.curPitch
				if c.Handlers.GetLivePos != nil {
					baseX, baseY, baseZ, baseYaw, basePitch = c.Handlers.GetLivePos()
				}
				nx, ny, nz := float64(x), float64(y), float64(z)
				nyaw, npitch := float32(yaw), float32(pitch)
				if f&0x01 != 0 {
					nx += baseX
				}
				if f&0x02 != 0 {
					ny += baseY
				}
				if f&0x04 != 0 {
					nz += baseZ
				}
				if f&0x08 != 0 {
					nyaw += baseYaw
				}
				if f&0x10 != 0 {
					npitch += basePitch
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

		case S2CPlayStartConfiguration:
			// MC 26.4.1 server-initiated reconfiguration: acknowledge and re-run Configuration phase.
			_ = c.WritePacket(pk.Marshal(C2SPlayConfigurationAcknowledged))
			c.playerLoadedSent = false
			if err := c.configure(); err != nil {
				return fmt.Errorf("reconfigure: %w", err)
			}

		case S2CPlayResourcePackPush:
			var (
				packID   pk.UUID
				url      pk.String
				hash     pk.String
				required pk.Boolean
			)
			if err := p.Scan(&packID, &url, &hash, &required); err == nil {
				if bool(required) {
					_ = c.WritePacket(pk.Marshal(C2SPlayResourcePack, packID, pk.VarInt(3))) // ACCEPTED
					_ = c.WritePacket(pk.Marshal(C2SPlayResourcePack, packID, pk.VarInt(0))) // SUCCESSFULLY_LOADED
				} else {
					_ = c.WritePacket(pk.Marshal(C2SPlayResourcePack, packID, pk.VarInt(1))) // DECLINED
				}
			}

		case S2CPlayRespawn:
			c.playerLoadedSent = false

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

		case S2CPlayPlayerCombatKill:
			if c.Handlers.OnCombatKill != nil {
				var deathMsg string
				r := bytes.NewReader(p.Data)
				var pid pk.VarInt
				if _, err := pid.ReadFrom(r); err == nil {
					if s, err := readNBTText(r); err == nil {
						deathMsg = strings.TrimSpace(s)
					}
				}
				c.Handlers.OnCombatKill(deathMsg)
			}

		case S2CPlayGameEvent:
			var event pk.UnsignedByte
			var value pk.Float
			if err := p.Scan(&event, &value); err == nil && event == 4 {
				if c.Handlers.OnWinGame != nil {
					c.Handlers.OnWinGame()
				} else {
					_ = c.SendRespawn()
				}
			}

		case S2CPlaySystemChat:
			msg, overlay := decodeSystemChat(p.Data)
			if c.Handlers.OnSystemChat != nil {
				c.Handlers.OnSystemChat(msg, overlay)
			}

		case S2CPlayPlayerInfoUpdate:
			c.trackPlayerNamesFromInfoUpdate(p.Data)

		case S2CPlayPlayerInfoRemove:
			r := bytes.NewReader(p.Data)
			var count pk.VarInt
			if _, err := count.ReadFrom(r); err == nil {
				for i := 0; i < int(count); i++ {
					var u pk.UUID
					if _, err := u.ReadFrom(r); err != nil {
						break
					}
					delete(c.playerNames, uuid.UUID(u))
				}
			}

		case S2CPlayPlayerChat:
			sender, msg, ok := c.decodePlayerChat(p.Data)
			if ok && c.Handlers.OnPlayerChat != nil {
				c.Handlers.OnPlayerChat(sender, msg)
			}

		case S2CPlayDisguisedChat:
			sender, msg, ok := decodeDisguisedChat(p.Data)
			if ok && c.Handlers.OnPlayerChat != nil {
				c.Handlers.OnPlayerChat(sender, msg)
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

// ReadNBTText decodes a network-format NBT TextComponent from r and returns its plain text.
func ReadNBTText(r io.Reader) (string, error) {
	return readNBTText(r)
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

// trackPlayerNamesFromInfoUpdate extracts ADD_PLAYER (bit 0) UUID -> username entries for chat sender fallback.
func (c *Client) trackPlayerNamesFromInfoUpdate(data []byte) {
	r := bytes.NewReader(data)
	actions, err := r.ReadByte()
	if err != nil || actions&0x01 == 0 {
		return
	}
	var count pk.VarInt
	if _, err := count.ReadFrom(r); err != nil || count < 0 || count > 10000 {
		return
	}
	for i := 0; i < int(count); i++ {
		var u pk.UUID
		if _, err := u.ReadFrom(r); err != nil {
			return
		}
		// bit 0: ADD_PLAYER -> name(String), properties(List)
		if actions&0x01 != 0 {
			var name pk.String
			if _, err := name.ReadFrom(r); err != nil {
				return
			}
			if name != "" {
				c.playerNames[uuid.UUID(u)] = string(name)
			}
			var propCount pk.VarInt
			if _, err := propCount.ReadFrom(r); err != nil {
				return
			}
			for j := 0; j < int(propCount); j++ {
				var pn, pv pk.String
				var signed pk.Boolean
				if _, err := pn.ReadFrom(r); err != nil {
					return
				}
				if _, err := pv.ReadFrom(r); err != nil {
					return
				}
				if _, err := signed.ReadFrom(r); err != nil {
					return
				}
				if signed {
					var sig pk.String
					if _, err := sig.ReadFrom(r); err != nil {
						return
					}
				}
			}
		}
		// If there are multiple entries, skip remaining action bits so we stay aligned for entry i+1.
		if i+1 < int(count) {
			if !skipPlayerInfoOtherActions(r, actions) {
				return
			}
		}
	}
}

func skipPlayerInfoOtherActions(r *bytes.Reader, actions byte) bool {
	if actions&0x02 != 0 { // INITIALIZE_CHAT
		var has pk.Boolean
		if _, err := has.ReadFrom(r); err != nil {
			return false
		}
		if has {
			var sid pk.UUID
			var exp pk.Long
			if _, err := sid.ReadFrom(r); err != nil {
				return false
			}
			if _, err := exp.ReadFrom(r); err != nil {
				return false
			}
			for k := 0; k < 2; k++ { // publicKey bytes, keySignature bytes
				var n pk.VarInt
				if _, err := n.ReadFrom(r); err != nil || n < 0 || int(n) > r.Len() {
					return false
				}
				if _, err := r.Seek(int64(n), io.SeekCurrent); err != nil {
					return false
				}
			}
		}
	}
	if actions&0x04 != 0 { // UPDATE_GAME_MODE
		var gm pk.VarInt
		if _, err := gm.ReadFrom(r); err != nil {
			return false
		}
	}
	if actions&0x08 != 0 { // UPDATE_LISTED
		var listed pk.Boolean
		if _, err := listed.ReadFrom(r); err != nil {
			return false
		}
	}
	if actions&0x10 != 0 { // UPDATE_LATENCY
		var lat pk.VarInt
		if _, err := lat.ReadFrom(r); err != nil {
			return false
		}
	}
	if actions&0x20 != 0 { // UPDATE_DISPLAY_NAME
		var has pk.Boolean
		if _, err := has.ReadFrom(r); err != nil {
			return false
		}
		if has {
			if _, err := readNBTText(r); err != nil {
				return false
			}
		}
	}
	if actions&0x40 != 0 { // UPDATE_LIST_ORDER
		var order pk.VarInt
		if _, err := order.ReadFrom(r); err != nil {
			return false
		}
	}
	if actions&0x80 != 0 { // UPDATE_HAT
		var hat pk.Boolean
		if _, err := hat.ReadFrom(r); err != nil {
			return false
		}
	}
	return true
}

// decodePlayerChat decodes ClientboundPlayerChatPacket (MC 26.4.1):
// globalIndex(VarInt), sender(UUID), index(VarInt), signature(Optional<256B>),
// body(content String, timestamp Long, salt Long, lastSeen List<Packed>),
// unsignedContent(Optional<Component>), filterMask, chatType(Bound).
func (c *Client) decodePlayerChat(data []byte) (sender, msg string, ok bool) {
	r := bytes.NewReader(data)
	var globalIdx pk.VarInt
	if _, err := globalIdx.ReadFrom(r); err != nil {
		return "", "", false
	}
	var senderUUID pk.UUID
	if _, err := senderUUID.ReadFrom(r); err != nil {
		return "", "", false
	}
	var idx pk.VarInt
	if _, err := idx.ReadFrom(r); err != nil {
		return "", "", false
	}
	var hasSig pk.Boolean
	if _, err := hasSig.ReadFrom(r); err != nil {
		return "", "", false
	}
	if hasSig {
		if r.Len() < 256 {
			return "", "", false
		}
		_, _ = r.Seek(256, io.SeekCurrent)
	}

	// SignedMessageBody$Packed
	var content pk.String
	if _, err := content.ReadFrom(r); err != nil {
		return "", "", false
	}
	msg = string(content)
	if name, found := c.playerNames[uuid.UUID(senderUUID)]; found && name != "" {
		sender = name
	} else {
		sender = uuid.UUID(senderUUID).String()
	}

	// Best-effort parse remaining fields to get unsignedContent and ChatType$Bound.name
	var ts, salt pk.Long
	if _, err := ts.ReadFrom(r); err != nil {
		return sender, msg, true
	}
	if _, err := salt.ReadFrom(r); err != nil {
		return sender, msg, true
	}
	var lsCount pk.VarInt
	if _, err := lsCount.ReadFrom(r); err != nil || lsCount < 0 || lsCount > 64 {
		return sender, msg, true
	}
	for i := 0; i < int(lsCount); i++ {
		var sigID pk.VarInt
		if _, err := sigID.ReadFrom(r); err != nil {
			return sender, msg, true
		}
		if sigID == 0 {
			if r.Len() < 256 {
				return sender, msg, true
			}
			_, _ = r.Seek(256, io.SeekCurrent)
		}
	}

	var hasUnsigned pk.Boolean
	if _, err := hasUnsigned.ReadFrom(r); err != nil {
		return sender, msg, true
	}
	if hasUnsigned {
		if uc, err := readNBTText(r); err == nil && uc != "" {
			msg = uc
		}
	}

	// FilterMask: VarInt type (0=PASS_THROUGH, 1=FULLY_FILTERED, 2=PARTIALLY_FILTERED + BitSet)
	var fmType pk.VarInt
	if _, err := fmType.ReadFrom(r); err != nil {
		return sender, msg, true
	}
	if fmType == 2 {
		var longCnt pk.VarInt
		if _, err := longCnt.ReadFrom(r); err != nil || longCnt < 0 || int64(longCnt)*8 > int64(r.Len()) {
			return sender, msg, true
		}
		_, _ = r.Seek(int64(longCnt)*8, io.SeekCurrent)
	}

	// ChatType$Bound: chatType(Holder VarInt), name(Component), targetName(Optional<Component>)
	var chatTypeHolder pk.VarInt
	if _, err := chatTypeHolder.ReadFrom(r); err != nil || chatTypeHolder == 0 {
		return sender, msg, true
	}
	if boundName, err := readNBTText(r); err == nil && boundName != "" {
		sender = boundName
	}
	return sender, msg, true
}

func decodeDisguisedChat(data []byte) (sender, msg string, ok bool) {
	r := bytes.NewReader(data)
	m, err := readNBTText(r)
	if err != nil {
		return "", "", false
	}
	var chatTypeHolder pk.VarInt
	if _, err := chatTypeHolder.ReadFrom(r); err != nil || chatTypeHolder == 0 {
		return "", m, true
	}
	name, _ := readNBTText(r)
	return name, m, true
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
