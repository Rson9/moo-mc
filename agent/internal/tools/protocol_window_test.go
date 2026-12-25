package tools

import (
	"bytes"
	"testing"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/proto"
)

func TestBuildContainerClickPacketWireFormat(t *testing.T) {
	p := buildContainerClickPacket(3, 17, 12, 0, clickModeQuickMove)
	if p.ID != proto.C2SPlayContainerClick {
		t.Fatalf("packet ID = 0x%x, want 0x%x", p.ID, proto.C2SPlayContainerClick)
	}
	r := bytes.NewReader(p.Data)
	var (
		winID    pk.VarInt
		stateID  pk.VarInt
		slot     pk.Short
		button   pk.Byte
		mode     pk.VarInt
		changed  pk.VarInt
		hasCarry pk.Boolean
	)
	for _, f := range []pk.FieldDecoder{&winID, &stateID, &slot, &button, &mode, &changed, &hasCarry} {
		if _, err := f.ReadFrom(r); err != nil {
			t.Fatalf("decode failed: %v", err)
		}
	}
	if winID != 3 || stateID != 17 || slot != 12 || button != 0 || int32(mode) != clickModeQuickMove || changed != 0 || hasCarry != false {
		t.Fatalf("unexpected decoded fields: win=%d state=%d slot=%d btn=%d mode=%d changed=%d carry=%v",
			winID, stateID, slot, button, mode, changed, hasCarry)
	}
	if r.Len() != 0 {
		t.Fatalf("unexpected %d trailing bytes", r.Len())
	}
}

func TestPunchPacketZeroBytes(t *testing.T) {
	p := pk.Marshal(proto.C2SPlayPunch)
	if p.ID != proto.C2SPlayPunch {
		t.Fatalf("packet ID = 0x%x, want 0x%x", p.ID, proto.C2SPlayPunch)
	}
	if len(p.Data) != 0 {
		t.Fatalf("ServerboundPunchPacket must be 0 bytes in MC 26.4.1, got %d", len(p.Data))
	}
}

func TestWeaponAttackCooldownVanilla(t *testing.T) {
	if got := weaponAttackCooldown("wooden_sword"); got.Milliseconds() != 625 {
		t.Fatalf("sword cooldown = %v, want 625ms", got)
	}
	if got := weaponAttackCooldown("wooden_axe"); got.Milliseconds() != 1250 {
		t.Fatalf("wooden_axe cooldown = %v, want 1250ms", got)
	}
	if got := weaponAttackCooldown("iron_axe"); got.Milliseconds() != 1111 {
		t.Fatalf("iron_axe cooldown = %v, want 1111ms", got)
	}
	if got := weaponAttackCooldown("diamond_axe"); got.Milliseconds() != 1000 {
		t.Fatalf("diamond_axe cooldown = %v, want 1000ms", got)
	}
	if got := weaponAttackCooldown(""); got.Milliseconds() != 250 {
		t.Fatalf("bare hand cooldown = %v, want 250ms", got)
	}
}
