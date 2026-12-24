package proto

import (
	"encoding/binary"
	"io"
	"math"

	pk "github.com/Tnze/go-mc/net/packet"
)

// LpVec3 encodes a Minecraft 26.4.1 Low-Precision Vec3 (net.minecraft.network.LpVec3).
type LpVec3 struct {
	X, Y, Z float64
}

func (v LpVec3) WriteTo(w io.Writer) (int64, error) {
	maxAbs := math.Max(math.Abs(v.X), math.Max(math.Abs(v.Y), math.Abs(v.Z)))
	if maxAbs < 3.051944088384301e-5 {
		n, err := w.Write([]byte{0})
		return int64(n), err
	}
	scale := int64(math.Ceil(maxAbs))
	hasCont := scale > 3
	header := scale & 3
	if hasCont {
		header |= 4
	}
	pack := func(val float64) uint64 {
		q := math.Round(((val/float64(scale))*0.5 + 0.5) * 32766.0)
		if q < 0 {
			q = 0
		} else if q > 32766 {
			q = 32766
		}
		return uint64(q)
	}
	packed := uint64(header) | (pack(v.X) << 3) | (pack(v.Y) << 18) | (pack(v.Z) << 33)
	var buf [6]byte
	buf[0] = byte(packed & 0xFF)
	buf[1] = byte((packed >> 8) & 0xFF)
	binary.BigEndian.PutUint32(buf[2:6], uint32(packed>>16))
	n, err := w.Write(buf[:])
	total := int64(n)
	if err != nil {
		return total, err
	}
	if hasCont {
		m, err := pk.VarInt(scale >> 2).WriteTo(w)
		total += m
		return total, err
	}
	return total, nil
}

// SendRespawn sends C2SPlayClientCommand(0) (PERFORM_RESPAWN).
func (c *Client) SendRespawn() error {
	return c.WritePacket(pk.Marshal(C2SPlayClientCommand, pk.VarInt(0)))
}
