package maprender

import (
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestRenderMinimapPNG(t *testing.T) {
	w := world.New()
	w.SetPos(304.5, 66.0, -468.5, 90, 0, true)
	for _, tc := range []struct {
		name string
		fn   func(*world.World) ([]byte, error)
	}{
		{"iso", RenderIso},
		{"pov", RenderPOV},
		{"minimap", RenderMinimapPNG},
	} {
		pngBytes, err := tc.fn(w)
		if err != nil {
			t.Fatalf("%s failed: %v", tc.name, err)
		}
		if len(pngBytes) < 100 || string(pngBytes[:4]) != "\x89PNG" {
			t.Fatalf("%s invalid PNG output (len=%d)", tc.name, len(pngBytes))
		}
	}
}
