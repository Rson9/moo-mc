package tools

import (
	"context"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// MC 26.4.1 ContainerInput enum values for ServerboundContainerClickPacket.
const (
	clickModePickup    int32 = 0
	clickModeQuickMove int32 = 1 // Shift-click transfer
	clickModeSwap      int32 = 2
	clickModeClone     int32 = 3
	clickModeThrow     int32 = 4
)

// buildContainerClickPacket builds a wire-accurate MC 26.4.1 ServerboundContainerClickPacket.
// Passing empty changedSlots and empty HashedStack instructs the server to execute the click
// authoritatively and sync back the updated container slots.
func buildContainerClickPacket(winID, stateID int32, slot int16, button int8, mode int32) pk.Packet {
	return pk.Marshal(
		proto.C2SPlayContainerClick,
		pk.VarInt(winID),
		pk.VarInt(stateID),
		pk.Short(slot),
		pk.Byte(button),
		pk.VarInt(mode),
		pk.VarInt(0),      // changedSlots map length = 0
		pk.Boolean(false), // carriedItem HashedStack = EMPTY
	)
}

// openBlockWindow right-clicks a container/workstation block and waits for S2CPlayOpenScreen.
func (tb *Toolbox) openBlockWindow(ctx context.Context, bx, by, bz int) (int32, bool) {
	tb.World.Mu.Lock()
	tb.World.OpenWindowID = 0
	tb.World.Mu.Unlock()

	tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5)
	time.Sleep(40 * time.Millisecond)
	_ = tb.Client.WritePacket(pk.Marshal(
		proto.C2SPlayUseItemOn, pk.VarInt(0),
		pk.Long(world.EncodeBlockPos(bx, by, bz)),
		pk.VarInt(1), pk.Float(0.5), pk.Float(0.5), pk.Float(0.5),
		pk.Boolean(false), pk.Boolean(false), pk.VarInt(tb.Ctrl.NextSeq()),
	))
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPunch))
	tb.World.RecordSwing()

	deadline := time.Now().Add(700 * time.Millisecond)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return 0, false
		}
		tb.World.Mu.RLock()
		wid := tb.World.OpenWindowID
		tb.World.Mu.RUnlock()
		if wid != 0 {
			// Brief settle for initial S2CPlayContainerSetContent stateID.
			time.Sleep(60 * time.Millisecond)
			return wid, true
		}
		time.Sleep(30 * time.Millisecond)
	}
	return 0, false
}

func (tb *Toolbox) closeWindow(winID int32) {
	if winID == 0 {
		return
	}
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayContainerClose, pk.VarInt(winID)))
	tb.World.Mu.Lock()
	if tb.World.OpenWindowID == winID {
		tb.World.OpenWindowID = 0
		tb.World.OpenSlots = nil
	}
	tb.World.Mu.Unlock()
}

// clickContainerSlot sends a real MC 26.4.1 ServerboundContainerClickPacket and waits briefly for state sync.
func (tb *Toolbox) clickContainerSlot(winID int32, slot int16, button int8, mode int32) {
	tb.World.Mu.RLock()
	stateID := tb.World.WindowStateID
	tb.World.Mu.RUnlock()

	_ = tb.Client.WritePacket(buildContainerClickPacket(winID, stateID, slot, button, mode))

	deadline := time.Now().Add(180 * time.Millisecond)
	for time.Now().Before(deadline) {
		tb.World.Mu.RLock()
		curState := tb.World.WindowStateID
		tb.World.Mu.RUnlock()
		if curState != stateID {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}
