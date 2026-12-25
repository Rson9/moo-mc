package maprender

import (
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestRenderMinimapPNG(t *testing.T) {
	w := world.New()
	w.SetPos(304.5, 66.0, -468.5, 90, 0, true)
	for _, tc := range []struct {
		name  string
		fn    func(*world.World) ([]byte, error)
		magic string
	}{
		{"iso", RenderIso, "\x89PNG"},
		{"pov", RenderPOV, "\x89PNG"},
		{"minimap", RenderMinimapPNG, "\x89PNG"},
		{"pov_jpg", RenderPOVJPEG, "\xff\xd8\xff"},
		{"iso_jpg", RenderIsoJPEG, "\xff\xd8\xff"},
	} {
		data, err := tc.fn(w)
		if err != nil {
			t.Fatalf("%s failed: %v", tc.name, err)
		}
		if len(data) < 100 || string(data[:len(tc.magic)]) != tc.magic {
			t.Fatalf("%s invalid image output (len=%d)", tc.name, len(data))
		}
	}
}
