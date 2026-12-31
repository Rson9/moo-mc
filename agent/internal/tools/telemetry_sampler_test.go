package tools

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/telemetry"
	"github.com/minorcell/moo-mc/agent/internal/world"
	_ "modernc.org/sqlite"
)

func TestSampleMotionVectorSkipsSameDimTeleportAndRecordsNormalWalk(t *testing.T) {
	dir := t.TempDir()
	telemetry.Init(dir)

	w := world.New()
	w.Dimension = "minecraft:the_end"
	w.PositionReady = true
	w.X, w.Y, w.Z = -25.6, 66.0, -91.5
	tb := &Toolbox{World: w}

	prev := motionSnap{
		ready: true,
		at:    time.Now().Add(-5 * time.Second),
		dim:   "the_end",
		x:     -25.6, y: 66.0, z: -91.5,
	}

	// 1. Simulate End Gateway warp (-25,-91 -> -318,-976) with LastTeleportAt > prev.at -> MUST NOT emit fake 186m/s vector!
	w.X, w.Y, w.Z = -318.5, 57.0, -976.5
	w.LastTeleportAt = time.Now().Add(-1 * time.Second)
	tb.sampleMotionVector(&prev)

	// 2. Subsequent normal 6-block walk without teleport -> MUST emit clean ~1.2 m/s motion_vector!
	prev.at = time.Now().Add(-5 * time.Second)
	w.LastTeleportAt = prev.at.Add(-2 * time.Second)
	w.X, w.Y, w.Z = -312.5, 57.0, -976.5
	tb.sampleMotionVector(&prev)
	telemetry.Close()

	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "telemetry.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var cnt int
	var maxSpd float64
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(speed_mps), 0) FROM motion_vectors`).Scan(&cnt, &maxSpd); err != nil {
		t.Fatal(err)
	}
	if cnt != 1 || maxSpd > 5.0 {
		t.Fatalf("expected exactly 1 normal walk motion_vector (teleport skipped), got cnt=%d maxSpd=%.2f", cnt, maxSpd)
	}
	if !IsKnownToolName("observe") || IsKnownToolName("observ") || IsKnownToolName("read_placeholder</arg>") {
		t.Fatal("unexpected IsKnownToolName validation result")
	}
}
