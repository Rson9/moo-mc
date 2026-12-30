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

// ensureBlockWindow reuses an already-open container/workstation screen at (bx, by, bz)
// in 0ms/0 packets if the player is still within reach, avoiding pointless close+reopen cycles
// when performing consecutive chest/furnace/crafting_table operations!
func (tb *Toolbox) ensureBlockWindow(ctx context.Context, bx, by, bz int) (int32, bool) {
	if tb.World != nil {
		tb.World.Mu.RLock()
		curID := tb.World.OpenWindowID
		px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
		tb.World.Mu.RUnlock()
		if curID != 0 && tb.openWinID == curID && tb.openWinPos == [3]int{bx, by, bz} &&
			dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py+1.62, pz) <= 4.8 {
			return curID, true
		}
		if curID != 0 {
			tb.closeWindow(curID)
		}
	}
	return tb.openBlockWindow(ctx, bx, by, bz)
}

// closeActiveWindow closes whichever block container screen is currently open (if any).
func (tb *Toolbox) closeActiveWindow() {
	if tb == nil || tb.World == nil {
		return
	}
	tb.World.Mu.RLock()
	wid := tb.World.OpenWindowID
	tb.World.Mu.RUnlock()
	if wid != 0 {
		tb.closeWindow(wid)
	}
}

// openBlockWindow right-clicks a container/workstation block and waits for S2CPlayOpenScreen.
func (tb *Toolbox) openBlockWindow(ctx context.Context, bx, by, bz int) (int32, bool) {
	tb.World.Mu.Lock()
	tb.World.OpenWindowID = 0
	tb.World.Mu.Unlock()

	tb.Ctrl.LookAtFast(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5)
	time.Sleep(25 * time.Millisecond)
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
			tb.openWinID = wid
			tb.openWinPos = [3]int{bx, by, bz}
			// Brief settle for initial S2CPlayContainerSetContent stateID.
			time.Sleep(35 * time.Millisecond)
			return wid, true
		}
		time.Sleep(15 * time.Millisecond)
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
	if tb.openWinID == winID {
		tb.openWinID = 0
		tb.openWinPos = [3]int{}
	}
}

// clickContainerSlot sends a real MC 26.4.1 ServerboundContainerClickPacket using the exact
// window-scoped stateID (PlayerWindowStateID for winID==0, WindowStateID for open containers)
// and waits briefly for the server's authoritative state sync.
func (tb *Toolbox) clickContainerSlot(winID int32, slot int16, button int8, mode int32) {
	readState := func() int32 {
		tb.World.Mu.RLock()
		defer tb.World.Mu.RUnlock()
		if winID == 0 {
			return tb.World.PlayerWindowStateID
		}
		return tb.World.WindowStateID
	}
	stateID := readState()

	_ = tb.Client.WritePacket(buildContainerClickPacket(winID, stateID, slot, button, mode))

	deadline := time.Now().Add(150 * time.Millisecond)
	for time.Now().Before(deadline) {
		if readState() != stateID {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
