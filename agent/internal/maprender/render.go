package maprender

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"strings"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func blockColor(name string) color.RGBA {
	switch {
	case name == "water" || name == "bubble_column":
		return color.RGBA{45, 105, 215, 255}
	case name == "lava":
		return color.RGBA{235, 95, 25, 255}
	case name == "grass_block" || name == "moss_block":
		return color.RGBA{95, 160, 68, 255}
	case strings.Contains(name, "leaves"):
		return color.RGBA{60, 128, 52, 255}
	case strings.Contains(name, "sand") || name == "sandstone":
		return color.RGBA{218, 206, 152, 255}
	case strings.Contains(name, "dirt") || name == "farmland" || name == "mud":
		return color.RGBA{138, 98, 66, 255}
	case strings.Contains(name, "planks") || strings.Contains(name, "oak_") || strings.Contains(name, "spruce_") || strings.Contains(name, "birch_") || strings.Contains(name, "cherry_"):
		return color.RGBA{168, 128, 78, 255}
	case strings.Contains(name, "log") || strings.Contains(name, "wood"):
		return color.RGBA{105, 78, 52, 255}
	case strings.Contains(name, "deepslate") || strings.Contains(name, "blackstone"):
		return color.RGBA{72, 74, 82, 255}
	case strings.Contains(name, "stone") || strings.Contains(name, "cobble") || strings.Contains(name, "gravel") || strings.Contains(name, "andesite"):
		return color.RGBA{132, 134, 138, 255}
	case strings.Contains(name, "netherrack") || strings.Contains(name, "nether_bricks"):
		return color.RGBA{118, 46, 46, 255}
	case strings.Contains(name, "terracotta") || strings.Contains(name, "calcite") || strings.Contains(name, "quartz"):
		return color.RGBA{214, 208, 198, 255}
	case strings.Contains(name, "chest") || name == "barrel" || name == "crafting_table":
		return color.RGBA{185, 130, 50, 255}
	case strings.Contains(name, "bed"):
		return color.RGBA{205, 55, 55, 255}
	case strings.Contains(name, "ore"):
		return color.RGBA{196, 172, 108, 255}
	case strings.Contains(name, "torch") || strings.Contains(name, "lantern") || name == "glowstone":
		return color.RGBA{255, 225, 100, 255}
	case name == "wheat" || name == "carrots" || name == "potatoes" || name == "sugar_cane" || name == "melon":
		return color.RGBA{168, 196, 68, 255}
	case name == "air" || name == "cave_air" || name == "":
		return color.RGBA{22, 26, 34, 255}
	default:
		return color.RGBA{145, 145, 150, 255}
	}
}

func shade(c color.RGBA, deltaY int) color.RGBA {
	mul := 1.0
	if deltaY > 0 {
		mul = 1.14
	} else if deltaY < 0 {
		mul = 0.84
	}
	clamp := func(v float64) uint8 {
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return uint8(v)
	}
	return color.RGBA{
		R: clamp(float64(c.R) * mul),
		G: clamp(float64(c.G) * mul),
		B: clamp(float64(c.B) * mul),
		A: 255,
	}
}

func drawDisc(img *image.RGBA, cx, cy, r int, col color.RGBA) {
	b := img.Bounds()
	for dy := -r; dy <= r; dy++ {
		for dx := -r; dx <= r; dx++ {
			if dx*dx+dy*dy <= r*r {
				px, py := cx+dx, cy+dy
				if px >= b.Min.X && px < b.Max.X && py >= b.Min.Y && py < b.Max.Y {
					img.SetRGBA(px, py, col)
				}
			}
		}
	}
}

// RenderMinimapPNG renders a 512x512 top-down height-shaded minimap centered on Moo_Agent
// directly from in-memory chunks + entity positions (zero GPU, ~15ms, <2 MiB).
func RenderMinimapPNG(w *world.World) ([]byte, error) {
	return renderTopDownMap(w, 32, 8, false)
}

// RenderMap renders a 1024x1024 HD top-down orthographic terrain map (128x128 blocks, subtle chunk grid).
func RenderMap(w *world.World) ([]byte, error) {
	return renderTopDownMap(w, 64, 8, true)
}

func renderTopDownMap(w *world.World, radius, scale int, chunkGrid bool) ([]byte, error) {
	size := radius * 2 * scale
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	if w == nil {
		var buf bytes.Buffer
		err := png.Encode(&buf, img)
		return buf.Bytes(), err
	}

	w.Mu.RLock()
	px, py, pz := w.X, w.Y, w.Z
	yawDeg := w.Yaw
	selfID := w.EntityID
	ents := make([]world.Entity, 0, len(w.Entities))
	for _, e := range w.Entities {
		if e.ID != selfID {
			ents = append(ents, *e)
		}
	}
	w.Mu.RUnlock()

	cx, cy, cz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	span := radius * 2
	topY := make([]int, span*span)
	topName := make([]string, span*span)

	for dz := -radius; dz < radius; dz++ {
		for dx := -radius; dx < radius; dx++ {
			wx, wz := cx+dx, cz+dz
			bestY := cy - 20
			bestName := "air"
			for y := cy + 32; y >= cy-20; y-- {
				n := w.GetBlockName(wx, y, wz)
				if !world.IsAir(n) {
					bestY = y
					bestName = n
					break
				}
			}
			idx := (dz+radius)*span + (dx + radius)
			topY[idx] = bestY
			topName[idx] = bestName
		}
	}

	for dz := 0; dz < span; dz++ {
		wz := cz + dz - radius
		isChunkZ := chunkGrid && (wz&15 == 0)
		for dx := 0; dx < span; dx++ {
			wx := cx + dx - radius
			isChunkX := chunkGrid && (wx&15 == 0)
			idx := dz*span + dx
			dy := 0
			if dz > 0 {
				dy = topY[idx] - topY[(dz-1)*span+dx]
			}
			col := shade(blockColor(topName[idx]), dy)
			for sy := 0; sy < scale; sy++ {
				for sx := 0; sx < scale; sx++ {
					c := col
					if (isChunkZ && sy == 0) || (isChunkX && sx == 0) {
						c = color.RGBA{
							R: uint8(float64(c.R)*0.82 + 255*0.18),
							G: uint8(float64(c.G)*0.82 + 255*0.18),
							B: uint8(float64(c.B)*0.82 + 255*0.18),
							A: 255,
						}
					}
					img.SetRGBA(dx*scale+sx, dz*scale+sy, c)
				}
			}
		}
	}

	// Draw nearby entities (players = cyan, hostiles = red, villagers/golems = yellow)
	for _, e := range ents {
		ex := int(math.Round((e.X - px + float64(radius)) * float64(scale)))
		ez := int(math.Round((e.Z - pz + float64(radius)) * float64(scale)))
		if ex < 4 || ex >= size-4 || ez < 4 || ez >= size-4 {
			continue
		}
		switch {
		case e.TypeName == "player":
			drawDisc(img, ex, ez, 6, color.RGBA{0, 0, 0, 255})
			drawDisc(img, ex, ez, 5, color.RGBA{40, 225, 255, 255})
		case world.HostileNames[e.TypeName]:
			drawDisc(img, ex, ez, 4, color.RGBA{235, 50, 50, 255})
		case e.TypeName == "villager" || e.TypeName == "iron_golem":
			drawDisc(img, ex, ez, 4, color.RGBA{245, 215, 65, 255})
		}
	}

	// Draw Moo_Agent at center with facing indicator
	center := radius * scale
	rad := float64(yawDeg) * math.Pi / 180.0
	fx := center + int(math.Round(-math.Sin(rad)*14))
	fz := center + int(math.Round(math.Cos(rad)*14))
	drawDisc(img, fx, fz, 4, color.RGBA{255, 255, 255, 255})
	drawDisc(img, center, center, 8, color.RGBA{15, 20, 15, 255})
	drawDisc(img, center, center, 6, color.RGBA{80, 255, 80, 255})

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
