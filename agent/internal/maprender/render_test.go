package maprender

import (
	"bytes"
	"image/png"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestRenderAllModes(t *testing.T) {
	w := world.New()
	w.SetPos(304.5, 66.0, -468.5, 90, 0, true)
	for _, tc := range []struct {
		name  string
		fn    func(*world.World) ([]byte, error)
		magic string
		wantW int
		wantH int
	}{
		{"pov", RenderPOV, "\x89PNG", 1280, 720},
		{"third", RenderThird, "\x89PNG", 1280, 720},
		{"aerial", RenderAerial, "\x89PNG", 1280, 720},
		{"iso_alias", RenderIso, "\x89PNG", 1280, 720},
		{"map", RenderMap, "\x89PNG", 1024, 1024},
		{"minimap", RenderMinimapPNG, "\x89PNG", 512, 512},
		{"pov_jpg", RenderPOVJPEG, "\xff\xd8\xff", 0, 0},
		{"iso_jpg", RenderIsoJPEG, "\xff\xd8\xff", 0, 0},
	} {
		data, err := tc.fn(w)
		if err != nil {
			t.Fatalf("%s failed: %v", tc.name, err)
		}
		if len(data) < 100 || string(data[:len(tc.magic)]) != tc.magic {
			t.Fatalf("%s invalid image output (len=%d)", tc.name, len(data))
		}
		if tc.wantW > 0 {
			cfg, err := png.DecodeConfig(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("%s png.DecodeConfig failed: %v", tc.name, err)
			}
			if cfg.Width != tc.wantW || cfg.Height != tc.wantH {
				t.Fatalf("%s dimensions = %dx%d, want %dx%d", tc.name, cfg.Width, cfg.Height, tc.wantW, tc.wantH)
			}
		}
	}
}
