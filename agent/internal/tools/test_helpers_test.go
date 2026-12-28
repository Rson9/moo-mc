package tools

import (
	"encoding/binary"
	"io"
	"net"
	"sync"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/rcon"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func readTestRCONPacket(r io.Reader) (id int32, ptype int32, body string, err error) {
	var lenBuf [4]byte
	if _, err = io.ReadFull(r, lenBuf[:]); err != nil {
		return 0, 0, "", err
	}
	length := int32(binary.LittleEndian.Uint32(lenBuf[:]))
	payload := make([]byte, length)
	if _, err = io.ReadFull(r, payload); err != nil {
		return 0, 0, "", err
	}
	id = int32(binary.LittleEndian.Uint32(payload[0:4]))
	ptype = int32(binary.LittleEndian.Uint32(payload[4:8]))
	body = string(payload[8 : length-2])
	return id, ptype, body, nil
}

func encodeTestRCONPacket(id, ptype int32, body string) []byte {
	bodyBytes := []byte(body)
	length := int32(4 + 4 + len(bodyBytes) + 2)
	buf := make([]byte, 4+length)
	binary.LittleEndian.PutUint32(buf[0:4], uint32(length))
	binary.LittleEndian.PutUint32(buf[4:8], uint32(id))
	binary.LittleEndian.PutUint32(buf[8:12], uint32(ptype))
	copy(buf[12:12+len(bodyBytes)], bodyBytes)
	return buf
}

// startMockRCON spins up a lightweight in-process RCON TCP server for unit tests.
func startMockRCON(t *testing.T, password string, handler func(cmd string) string) (*rcon.Client, *[]string, *sync.Mutex) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock rcon: %v", err)
	}
	var mu sync.Mutex
	var cmds []string

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				authed := false
				for {
					id, ptype, body, err := readTestRCONPacket(c)
					if err != nil {
						return
					}
					if ptype == 3 {
						if body == password {
							authed = true
							_, _ = c.Write(encodeTestRCONPacket(id, 2, ""))
						} else {
							_, _ = c.Write(encodeTestRCONPacket(-1, 2, ""))
						}
						continue
					}
					if ptype == 2 && authed {
						mu.Lock()
						cmds = append(cmds, body)
						mu.Unlock()
						resp := ""
						if handler != nil {
							resp = handler(body)
						}
						_, _ = c.Write(encodeTestRCONPacket(id, 2, resp))
					}
				}
			}(conn)
		}
	}()

	t.Cleanup(func() { _ = ln.Close() })
	return &rcon.Client{Addr: ln.Addr().String(), Password: password}, &cmds, &mu
}

func newTestChunkWorld(chunkCoords ...[2]int) *world.World {
	w := world.New()
	if len(chunkCoords) == 0 {
		chunkCoords = [][2]int{{0, 0}}
	}
	for _, cc := range chunkCoords {
		secs := make([]*world.Section, world.OverworldSections)
		for i := range secs {
			secs[i] = &world.Section{}
		}
		w.Chunks[world.ChunkKey{X: int32(cc[0]), Z: int32(cc[1])}] = &world.Chunk{
			X:        int32(cc[0]),
			Z:        int32(cc[1]),
			MinY:     world.OverworldMinY,
			Sections: secs,
		}
	}
	return w
}

func blockStateID(name string) int32 {
	for id := int32(1); id <= proto.MaxBlockStateID; id++ {
		if proto.BlockNameByState(id) == name {
			return id
		}
	}
	return 0
}
