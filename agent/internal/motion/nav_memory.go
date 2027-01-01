package motion

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

type navMemEntry struct {
	X    int   `json:"x"`
	Y    int   `json:"y"`
	Z    int   `json:"z"`
	AtMS int64 `json:"at_ms"`
}

type navMemFile struct {
	Version int           `json:"version"`
	Failed  []navMemEntry `json:"failed,omitempty"`
	Stuck   []navMemEntry `json:"stuck,omitempty"`
}

// SetNavMemoryPath binds the controller's cross-call navigation memory to a per-world state file
// so failed digs/places and recently stuck cells survive process restarts. It is navigation state,
// not telemetry.
func (ctl *Controller) SetNavMemoryPath(path string) {
	if ctl == nil {
		return
	}
	ctl.navMu.Lock()
	ctl.navPath = path
	ctl.navDirty = false
	loaded := make(map[BlockPos]time.Time)
	loadedStuck := make(map[BlockPos]time.Time)
	if path != "" {
		if raw, err := os.ReadFile(path); err == nil {
			var f navMemFile
			if json.Unmarshal(raw, &f) == nil {
				now := time.Now()
				nowMS := now.UnixMilli()
				for _, e := range f.Failed {
					if e.AtMS > nowMS {
						loaded[BlockPos{X: e.X, Y: e.Y, Z: e.Z}] = time.UnixMilli(e.AtMS)
					}
				}
				for _, e := range f.Stuck {
					if e.AtMS > nowMS {
						loadedStuck[BlockPos{X: e.X, Y: e.Y, Z: e.Z}] = time.UnixMilli(e.AtMS)
					}
				}
			}
		}
	}
	if ctl.navFailed == nil {
		ctl.navFailed = make(map[BlockPos]time.Time)
	}
	if ctl.navStuck == nil {
		ctl.navStuck = make(map[BlockPos]time.Time)
	}
	for bp, t := range loaded {
		if old, ok := ctl.navFailed[bp]; !ok || t.After(old) {
			ctl.navFailed[bp] = t
		}
	}
	for bp, t := range loadedStuck {
		if old, ok := ctl.navStuck[bp]; !ok || t.After(old) {
			ctl.navStuck[bp] = t
		}
	}
	ctl.navMu.Unlock()
}

func (ctl *Controller) saveNavMemory() {
	if ctl == nil {
		return
	}
	ctl.navMu.Lock()
	if !ctl.navDirty || ctl.navPath == "" {
		ctl.navMu.Unlock()
		return
	}
	nowMS := time.Now().UnixMilli()
	f := navMemFile{Version: 1}
	for bp, exp := range ctl.navFailed {
		if exp.UnixMilli() > nowMS {
			f.Failed = append(f.Failed, navMemEntry{X: bp.X, Y: bp.Y, Z: bp.Z, AtMS: exp.UnixMilli()})
		} else {
			delete(ctl.navFailed, bp)
		}
	}
	for bp, exp := range ctl.navStuck {
		if exp.UnixMilli() > nowMS {
			f.Stuck = append(f.Stuck, navMemEntry{X: bp.X, Y: bp.Y, Z: bp.Z, AtMS: exp.UnixMilli()})
		} else {
			delete(ctl.navStuck, bp)
		}
	}
	path := ctl.navPath
	ctl.navDirty = false
	ctl.navMu.Unlock()
	raw, err := json.Marshal(f)
	if err != nil {
		return
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0755)
	}
	tmp := path + ".tmp"
	if os.WriteFile(tmp, raw, 0644) == nil {
		_ = os.Rename(tmp, path)
	}
}
