package maprender

import (
	"testing"

	"github.com/minorcell/moo-mc/agent-go/internal/world"
)

func TestRenderMinimapPNG(t *testing.T) {
	w := world.New()
	w.SetPos(304.5, 66.0, -468.5, 90, 0, true)
	pngBytes, err := RenderMinimapPNG(w)
	if err != nil {
		t.Fatalf("RenderMinimapPNG failed: %v", err)
	}
	if len(pngBytes) < 100 || string(pngBytes[:4]) != "\x89PNG" {
		t.Fatalf("invalid PNG output (len=%d)", len(pngBytes))
	}
}
