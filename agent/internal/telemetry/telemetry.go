package telemetry

import (
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/policy"
	_ "modernc.org/sqlite"
)

const (
	chanBuffer    = 2048
	maxBatchSize  = 64
	flushInterval = 250 * time.Millisecond
	retentionDays = 30
)

const (
	ObsSchemaVer  = 4
	ActionExecVer = 3
	ObsVecDim     = 36
)

// RLTraceRecord is a full versioned MDP transition stored in telemetry.db (rl_traces)
// with hard version isolation (ObsSchemaVer/ActionExecVer) and raw outcome deltas so
// offline Colab trainers can dynamically recompute rewards without invalidating trajectories.
type RLTraceRecord struct {
	Source        string
	Dim           string
	EpisodeID     string
	ChosenBy      string // "nn" | "goap" | "explore" | "brain_expert"
	PolicyVer     string
	Model         string
	ValidMask     uint32
	Obs           [ObsVecDim]float32
	HasNextObs    bool
	NextObs       [ObsVecDim]float32
	Action        string
	Reward        float32
	DeltaInvVal   float32
	DeltaY        int
	DeltaHP       float32
	Done          bool
	OK            bool
	DurMs         int64
	ObsSchemaVer  int
	ActionExecVer int
}

type rawEvent struct {
	tsMs   int64
	event  string
	fields map[string]any
	rl     *RLTraceRecord
}

type logger struct {
	dir     string
	dbPath  string
	db      *sql.DB
	ch      chan rawEvent
	done    chan struct{}
	closeMu sync.Mutex
	closed  bool
	dropped atomic.Uint64
}

var (
	globalMu sync.RWMutex
	global   *logger
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS brain_turns (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	wake_reason TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	tools TEXT NOT NULL DEFAULT '',
	tool_count INTEGER NOT NULL DEFAULT 0,
	reply_len INTEGER NOT NULL DEFAULT 0,
	prompt_tok INTEGER NOT NULL DEFAULT 0,
	cached_tok INTEGER NOT NULL DEFAULT 0,
	comp_tok INTEGER NOT NULL DEFAULT 0,
	total_tok INTEGER NOT NULL DEFAULT 0,
	llm_ms INTEGER NOT NULL DEFAULT 0,
	ttft_ms INTEGER NOT NULL DEFAULT 0,
	stream_ms INTEGER NOT NULL DEFAULT 0,
	turn_cooldown_ms INTEGER NOT NULL DEFAULT 0,
	observe_masked INTEGER NOT NULL DEFAULT 0,
	reminders TEXT NOT NULL DEFAULT '',
	history_len INTEGER NOT NULL DEFAULT 0,
	finish_reason TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_brain_turns_ts ON brain_turns(ts_ms);

CREATE TABLE IF NOT EXISTS tool_calls (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	tool TEXT NOT NULL,
	desc TEXT NOT NULL DEFAULT '',
	args TEXT NOT NULL DEFAULT '',
	dur_ms INTEGER NOT NULL DEFAULT 0,
	ok INTEGER NOT NULL DEFAULT 1,
	reason TEXT NOT NULL DEFAULT '',
	dup INTEGER NOT NULL DEFAULT 0,
	dim TEXT NOT NULL DEFAULT '',
	x0 INTEGER NOT NULL DEFAULT 0,
	y0 INTEGER NOT NULL DEFAULT 0,
	z0 INTEGER NOT NULL DEFAULT 0,
	x1 INTEGER NOT NULL DEFAULT 0,
	y1 INTEGER NOT NULL DEFAULT 0,
	z1 INTEGER NOT NULL DEFAULT 0,
	hp0 REAL NOT NULL DEFAULT 0,
	hp1 REAL NOT NULL DEFAULT 0,
	food INTEGER NOT NULL DEFAULT 0,
	inv_used INTEGER NOT NULL DEFAULT 0,
	out_len INTEGER NOT NULL DEFAULT 0,
	out TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_tool_calls_ts ON tool_calls(ts_ms);
CREATE INDEX IF NOT EXISTS idx_tool_calls_tool_ok ON tool_calls(tool, ok);

CREATE TABLE IF NOT EXISTS compactions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	before_msgs INTEGER NOT NULL DEFAULT 0,
	real_user_cnt INTEGER NOT NULL DEFAULT 0,
	summary_tok INTEGER NOT NULL DEFAULT 0,
	latency_ms INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_compactions_ts ON compactions(ts_ms);

CREATE TABLE IF NOT EXISTS vitals (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	kind TEXT NOT NULL,
	dim TEXT NOT NULL DEFAULT '',
	x INTEGER NOT NULL DEFAULT 0,
	y INTEGER NOT NULL DEFAULT 0,
	z INTEGER NOT NULL DEFAULT 0,
	vy REAL NOT NULL DEFAULT 0,
	on_ground INTEGER NOT NULL DEFAULT 0,
	below_blk TEXT NOT NULL DEFAULT '',
	feet_blk TEXT NOT NULL DEFAULT '',
	eye_blk TEXT NOT NULL DEFAULT '',
	hp_before REAL NOT NULL DEFAULT 0,
	hp_after REAL NOT NULL DEFAULT 0,
	hp_delta REAL NOT NULL DEFAULT 0,
	food INTEGER NOT NULL DEFAULT 0,
	air INTEGER NOT NULL DEFAULT 0,
	on_fire INTEGER NOT NULL DEFAULT 0,
	reason TEXT NOT NULL DEFAULT '',
	hostile_nearby TEXT NOT NULL DEFAULT '',
	death_loop INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_vitals_ts ON vitals(ts_ms);
CREATE INDEX IF NOT EXISTS idx_vitals_kind ON vitals(kind);

CREATE TABLE IF NOT EXISTS reflexes (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	level TEXT NOT NULL DEFAULT '',
	msg TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_reflexes_ts ON reflexes(ts_ms);

CREATE TABLE IF NOT EXISTS tasks (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	phase TEXT NOT NULL,
	task_id TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL DEFAULT '',
	label TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT '',
	elapsed_sec REAL NOT NULL DEFAULT 0,
	done_steps INTEGER NOT NULL DEFAULT 0,
	total_steps INTEGER NOT NULL DEFAULT 0,
	summary TEXT NOT NULL DEFAULT '',
	inv_delta TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_tasks_ts ON tasks(ts_ms);
CREATE INDEX IF NOT EXISTS idx_tasks_kind_status ON tasks(kind, status);

CREATE TABLE IF NOT EXISTS chats (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	dir TEXT NOT NULL DEFAULT '',
	channel TEXT NOT NULL DEFAULT '',
	sender TEXT NOT NULL DEFAULT '',
	is_peer INTEGER NOT NULL DEFAULT 0,
	urgent INTEGER NOT NULL DEFAULT 0,
	text TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_chats_ts ON chats(ts_ms);

CREATE TABLE IF NOT EXISTS pathfinds (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	dim TEXT NOT NULL DEFAULT '',
	sx INTEGER NOT NULL DEFAULT 0,
	sy INTEGER NOT NULL DEFAULT 0,
	sz INTEGER NOT NULL DEFAULT 0,
	gx INTEGER NOT NULL DEFAULT 0,
	gy INTEGER NOT NULL DEFAULT 0,
	gz INTEGER NOT NULL DEFAULT 0,
	dist REAL NOT NULL DEFAULT 0,
	moved REAL NOT NULL DEFAULT 0,
	underground INTEGER NOT NULL DEFAULT 0,
	ok INTEGER NOT NULL DEFAULT 0,
	arrived INTEGER NOT NULL DEFAULT 0,
	reason TEXT NOT NULL DEFAULT '',
	replans INTEGER NOT NULL DEFAULT 0,
	nodes_expanded INTEGER NOT NULL DEFAULT 0,
	plan_ms INTEGER NOT NULL DEFAULT 0,
	exec_ms INTEGER NOT NULL DEFAULT 0,
	blocks_broken INTEGER NOT NULL DEFAULT 0,
	blocks_placed INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_pathfinds_ts ON pathfinds(ts_ms);
CREATE INDEX IF NOT EXISTS idx_pathfinds_ok_reason ON pathfinds(ok, reason);

CREATE TABLE IF NOT EXISTS goal_decisions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	kind TEXT NOT NULL DEFAULT '',
	dim TEXT NOT NULL DEFAULT '',
	target_block TEXT NOT NULL DEFAULT '',
	expected_blocks INTEGER NOT NULL DEFAULT 0,
	chosen_tool TEXT NOT NULL DEFAULT '',
	steps INTEGER NOT NULL DEFAULT 0,
	est_sec REAL NOT NULL DEFAULT 0,
	saved_sec REAL NOT NULL DEFAULT 0,
	ok INTEGER NOT NULL DEFAULT 0,
	dur_ms INTEGER NOT NULL DEFAULT 0,
	detail TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_goal_decisions_ts ON goal_decisions(ts_ms);

CREATE TABLE IF NOT EXISTS inv_evals (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	kind TEXT NOT NULL DEFAULT '',
	dim TEXT NOT NULL DEFAULT '',
	used_slots INTEGER NOT NULL DEFAULT 0,
	stash_count INTEGER NOT NULL DEFAULT 0,
	equip_count INTEGER NOT NULL DEFAULT 0,
	drop_count INTEGER NOT NULL DEFAULT 0,
	lowest_weight REAL NOT NULL DEFAULT 0,
	detail TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_inv_evals_ts ON inv_evals(ts_ms);

CREATE TABLE IF NOT EXISTS auto_steps (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	cycle INTEGER NOT NULL DEFAULT 0,
	dim TEXT NOT NULL DEFAULT '',
	x INTEGER NOT NULL DEFAULT 0,
	y INTEGER NOT NULL DEFAULT 0,
	z INTEGER NOT NULL DEFAULT 0,
	hp REAL NOT NULL DEFAULT 0,
	food INTEGER NOT NULL DEFAULT 0,
	inv_used INTEGER NOT NULL DEFAULT 0,
	underground INTEGER NOT NULL DEFAULT 0,
	has_chest INTEGER NOT NULL DEFAULT 0,
	rule_goal TEXT NOT NULL DEFAULT '',
	rule_weight REAL NOT NULL DEFAULT 0,
	nn_top_goal TEXT NOT NULL DEFAULT '',
	nn_top_prob REAL NOT NULL DEFAULT 0,
	chosen_goal TEXT NOT NULL DEFAULT '',
	action TEXT NOT NULL DEFAULT '',
	reward REAL NOT NULL DEFAULT 0,
	dur_ms INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_auto_steps_ts ON auto_steps(ts_ms);

CREATE TABLE IF NOT EXISTS rl_traces (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	source TEXT NOT NULL DEFAULT 'auto',
	dim TEXT NOT NULL DEFAULT '',
	obs_schema_ver INTEGER NOT NULL DEFAULT 2,
	action_exec_ver INTEGER NOT NULL DEFAULT 2,
	policy_ver TEXT NOT NULL DEFAULT 'moow-v1',
	model TEXT NOT NULL DEFAULT '',
	episode_id TEXT NOT NULL DEFAULT '',
	chosen_by TEXT NOT NULL DEFAULT 'goap',
	valid_mask INTEGER NOT NULL DEFAULT 0,
	obs_blob BLOB NOT NULL,
	next_obs_blob BLOB,
	action TEXT NOT NULL,
	reward REAL NOT NULL DEFAULT 0,
	delta_inv_val REAL NOT NULL DEFAULT 0,
	delta_y INTEGER NOT NULL DEFAULT 0,
	delta_hp REAL NOT NULL DEFAULT 0,
	done INTEGER NOT NULL DEFAULT 0,
	ok INTEGER NOT NULL DEFAULT 1,
	dur_ms INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_rl_traces_ts ON rl_traces(ts_ms);
CREATE INDEX IF NOT EXISTS idx_rl_traces_src_act ON rl_traces(source, action);

-- One row per distinct game world the agent has played in. Every event table can be attributed to a world by
-- ts_ms range; the primary fact tables (rl_traces, progress, tool_calls, brain_turns) also carry world_id directly
-- so training / analysis can filter by world without joins.
CREATE TABLE IF NOT EXISTS worlds (
	id TEXT PRIMARY KEY,
	server TEXT NOT NULL DEFAULT '',
	username TEXT NOT NULL DEFAULT '',
	build TEXT NOT NULL DEFAULT '',
	first_ts_ms INTEGER NOT NULL,
	last_ts_ms INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS lifecycles (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	kind TEXT NOT NULL DEFAULT '',
	username TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	detail TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_lifecycles_ts ON lifecycles(ts_ms);

CREATE TABLE IF NOT EXISTS planner_runs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	model TEXT NOT NULL DEFAULT '',
	effort TEXT NOT NULL DEFAULT '',
	ok INTEGER NOT NULL DEFAULT 0,
	finish_reason TEXT NOT NULL DEFAULT '',
	latency_ms INTEGER NOT NULL DEFAULT 0,
	prompt_tok INTEGER NOT NULL DEFAULT 0,
	comp_tok INTEGER NOT NULL DEFAULT 0,
	stage TEXT NOT NULL DEFAULT '',
	strategy TEXT NOT NULL DEFAULT '',
	reset_todos INTEGER NOT NULL DEFAULT 0,
	err TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_planner_runs_ts ON planner_runs(ts_ms);

CREATE TABLE IF NOT EXISTS misc_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	event TEXT NOT NULL,
	payload BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_misc_events_ts ON misc_events(ts_ms);

CREATE TABLE IF NOT EXISTS lessons (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	topic TEXT NOT NULL DEFAULT '',
	lesson TEXT NOT NULL,
	tags TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL DEFAULT 'agent',
	hits INTEGER NOT NULL DEFAULT 0,
	updated_ms INTEGER NOT NULL DEFAULT 0,
	used_count INTEGER NOT NULL DEFAULT 0,
	last_used_ms INTEGER NOT NULL DEFAULT 0,
	evidence TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_lessons_ts ON lessons(ts_ms);

-- Spatial ledger of every block the bot breaks/places (map-aware analytics: mess index, heatmaps, protection).
CREATE TABLE IF NOT EXISTS block_ops (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	op TEXT NOT NULL DEFAULT '',
	dim TEXT NOT NULL DEFAULT '',
	x INTEGER NOT NULL DEFAULT 0,
	y INTEGER NOT NULL DEFAULT 0,
	z INTEGER NOT NULL DEFAULT 0,
	px INTEGER NOT NULL DEFAULT 0,
	py INTEGER NOT NULL DEFAULT 0,
	pz INTEGER NOT NULL DEFAULT 0,
	block TEXT NOT NULL DEFAULT '',
	ok INTEGER NOT NULL DEFAULT 1,
	reason TEXT NOT NULL DEFAULT '',
	home INTEGER NOT NULL DEFAULT 0,
	structural INTEGER NOT NULL DEFAULT 0,
	ctx TEXT NOT NULL DEFAULT '',
	dur_ms INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_block_ops_ts ON block_ops(ts_ms);
CREATE INDEX IF NOT EXISTS idx_block_ops_xz ON block_ops(x, z);

-- Periodic world/progress snapshot (KPIs + context) so every change can be correlated with outcomes.
CREATE TABLE IF NOT EXISTS progress (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	build TEXT NOT NULL DEFAULT '',
	dim TEXT NOT NULL DEFAULT '',
	x INTEGER NOT NULL DEFAULT 0,
	y INTEGER NOT NULL DEFAULT 0,
	z INTEGER NOT NULL DEFAULT 0,
	hp REAL NOT NULL DEFAULT 0,
	food INTEGER NOT NULL DEFAULT 0,
	inv_used INTEGER NOT NULL DEFAULT 0,
	inv_value REAL NOT NULL DEFAULT 0,
	pick_tier INTEGER NOT NULL DEFAULT 0,
	edible INTEGER NOT NULL DEFAULT 0,
	focus TEXT NOT NULL DEFAULT '',
	stage TEXT NOT NULL DEFAULT '',
	todo TEXT NOT NULL DEFAULT '',
	task_kind TEXT NOT NULL DEFAULT '',
	farmland INTEGER NOT NULL DEFAULT 0,
	crops_mature INTEGER NOT NULL DEFAULT 0,
	crops_growing INTEGER NOT NULL DEFAULT 0,
	hydrated INTEGER NOT NULL DEFAULT 0,
	structures INTEGER NOT NULL DEFAULT 0,
	struct_total INTEGER NOT NULL DEFAULT 0,
	struct_missing INTEGER NOT NULL DEFAULT 0,
	chunks INTEGER NOT NULL DEFAULT 0,
	pois INTEGER NOT NULL DEFAULT 0,
	on_water INTEGER NOT NULL DEFAULT 0,
	vec_chunks INTEGER NOT NULL DEFAULT 0,
	vec_bytes INTEGER NOT NULL DEFAULT 0,
	scan_done INTEGER NOT NULL DEFAULT 0,
	scan_skip INTEGER NOT NULL DEFAULT 0,
	supply_hits INTEGER NOT NULL DEFAULT 0,
	supply_misses INTEGER NOT NULL DEFAULT 0,
	hostile_dist REAL NOT NULL DEFAULT 40,
	underground INTEGER NOT NULL DEFAULT 0,
	is_night INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_progress_ts ON progress(ts_ms);

-- Design / build / repair outcomes and per-structure health samples.
CREATE TABLE IF NOT EXISTS struct_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	kind TEXT NOT NULL DEFAULT '',
	sid TEXT NOT NULL DEFAULT '',
	skind TEXT NOT NULL DEFAULT '',
	total INTEGER NOT NULL DEFAULT 0,
	missing INTEGER NOT NULL DEFAULT 0,
	done INTEGER NOT NULL DEFAULT 0,
	remaining INTEGER NOT NULL DEFAULT 0,
	dur_ms INTEGER NOT NULL DEFAULT 0,
	detail TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_struct_events_ts ON struct_events(ts_ms);

-- Content-addressed spatio-temporal vector map snapshots (8-dim semantic feature vector + quadtree rectangles).
CREATE TABLE IF NOT EXISTS chunk_vectors (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	dim TEXT NOT NULL DEFAULT '',
	cx INTEGER NOT NULL DEFAULT 0,
	cz INTEGER NOT NULL DEFAULT 0,
	digest INTEGER NOT NULL DEFAULT 0,
	prev_digest INTEGER NOT NULL DEFAULT 0,
	trigger TEXT NOT NULL DEFAULT '',
	leaves INTEGER NOT NULL DEFAULT 0,
	max_err INTEGER NOT NULL DEFAULT 0,
	class_mask INTEGER NOT NULL DEFAULT 0,
	feat_vec BLOB NOT NULL,
	vec_blob BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_chunk_vectors_ts ON chunk_vectors(ts_ms);
CREATE INDEX IF NOT EXISTS idx_chunk_vectors_coord ON chunk_vectors(dim, cx, cz);

-- Compact 3D trajectory polyline vectors & risk-exposure context.
CREATE TABLE IF NOT EXISTS motion_vectors (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	dim TEXT NOT NULL DEFAULT '',
	x0 REAL NOT NULL DEFAULT 0,
	y0 REAL NOT NULL DEFAULT 0,
	z0 REAL NOT NULL DEFAULT 0,
	x1 REAL NOT NULL DEFAULT 0,
	y1 REAL NOT NULL DEFAULT 0,
	z1 REAL NOT NULL DEFAULT 0,
	dx REAL NOT NULL DEFAULT 0,
	dy REAL NOT NULL DEFAULT 0,
	dz REAL NOT NULL DEFAULT 0,
	speed_mps REAL NOT NULL DEFAULT 0,
	on_water INTEGER NOT NULL DEFAULT 0,
	underground INTEGER NOT NULL DEFAULT 0,
	is_night INTEGER NOT NULL DEFAULT 0,
	hostile_dist REAL NOT NULL DEFAULT 40,
	task_kind TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_motion_vectors_ts ON motion_vectors(ts_ms);
`

// Init starts (or replaces) the process-wide non-blocking SQLite WAL telemetry writer
// storing strongly-typed machine-ready tables at <dir>/telemetry.db.
func Init(dir string) {
	if dir == "" {
		return
	}
	_ = os.MkdirAll(dir, 0755)
	dbPath := filepath.Join(dir, "telemetry.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA temp_store=MEMORY;",
		"PRAGMA cache_size=-4000;",
	} {
		_, _ = db.Exec(pragma)
	}
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return
	}
	migrateRLTracesColumns(db)
	for _, tbl := range []string{"rl_traces", "progress", "tool_calls", "brain_turns"} {
		addColumnIfMissing(db, tbl, "world_id", "TEXT NOT NULL DEFAULT ''")
		_, _ = db.Exec("CREATE INDEX IF NOT EXISTS idx_" + tbl + "_world ON " + tbl + "(world_id)")
	}
	addColumnIfMissing(db, "auto_steps", "focus", "TEXT NOT NULL DEFAULT ''")
	addColumnIfMissing(db, "brain_turns", "effort", "TEXT NOT NULL DEFAULT ''")
	addColumnIfMissing(db, "lessons", "updated_ms", "INTEGER NOT NULL DEFAULT 0")
	addColumnIfMissing(db, "lessons", "used_count", "INTEGER NOT NULL DEFAULT 0")
	addColumnIfMissing(db, "lessons", "last_used_ms", "INTEGER NOT NULL DEFAULT 0")
	addColumnIfMissing(db, "lessons", "evidence", "TEXT NOT NULL DEFAULT ''")
	for _, pc := range [][2]string{
		{"vec_chunks", "INTEGER NOT NULL DEFAULT 0"},
		{"vec_bytes", "INTEGER NOT NULL DEFAULT 0"},
		{"scan_done", "INTEGER NOT NULL DEFAULT 0"},
		{"scan_skip", "INTEGER NOT NULL DEFAULT 0"},
		{"supply_hits", "INTEGER NOT NULL DEFAULT 0"},
		{"supply_misses", "INTEGER NOT NULL DEFAULT 0"},
		{"hostile_dist", "REAL NOT NULL DEFAULT 40"},
		{"underground", "INTEGER NOT NULL DEFAULT 0"},
		{"is_night", "INTEGER NOT NULL DEFAULT 0"},
	} {
		addColumnIfMissing(db, "progress", pc[0], pc[1])
	}

	for _, bc := range [][2]string{
		{"px", "INTEGER NOT NULL DEFAULT 0"},
		{"py", "INTEGER NOT NULL DEFAULT 0"},
		{"pz", "INTEGER NOT NULL DEFAULT 0"},
	} {
		addColumnIfMissing(db, "block_ops", bc[0], bc[1])
	}

	l := &logger{
		dir:    dir,
		dbPath: dbPath,
		db:     db,
		ch:     make(chan rawEvent, chanBuffer),
		done:   make(chan struct{}),
	}
	go l.loop()

	globalMu.Lock()
	old := global
	global = l
	globalMu.Unlock()
	if old != nil {
		old.close()
	}
}

var curWorld atomic.Value // string

// WorldID returns the id of the game world the agent is currently playing in ("" before SetWorld).
func WorldID() string {
	v, _ := curWorld.Load().(string)
	return v
}

// SetWorld registers (or resumes) the game world for this process and stamps all subsequent fact rows with it.
// A world is identified by WORLD_ID (explicit override, set it when resetting/recreating the server world);
// otherwise the most recent world previously seen on the same server address is resumed, else a new id is minted.
func SetWorld(server, username string) string {
	globalMu.RLock()
	l := global
	globalMu.RUnlock()
	if l == nil {
		return ""
	}
	id := strings.TrimSpace(os.Getenv("WORLD_ID"))
	if id == "" {
		_ = l.db.QueryRow(`SELECT id FROM worlds WHERE server=? ORDER BY first_ts_ms DESC LIMIT 1`, server).Scan(&id)
	}
	now := time.Now()
	if id == "" {
		id = "w" + now.Format("060102-1504")
	}
	_, _ = l.db.Exec(
		`INSERT INTO worlds(id,server,username,build,first_ts_ms,last_ts_ms) VALUES(?,?,?,?,?,?)
		 ON CONFLICT(id) DO UPDATE SET server=excluded.server, username=excluded.username, build=excluded.build, last_ts_ms=excluded.last_ts_ms`,
		id, server, username, BuildVersion(), now.UnixMilli(), now.UnixMilli(),
	)
	curWorld.Store(id)
	return id
}

func (l *logger) touchWorld() {
	if id := WorldID(); id != "" {
		_, _ = l.db.Exec(`UPDATE worlds SET last_ts_ms=? WHERE id=?`, time.Now().UnixMilli(), id)
	}
}

// DBPath returns the active telemetry.db path, or empty string if uninitialized.
func DBPath() string {
	globalMu.RLock()
	l := global
	globalMu.RUnlock()
	if l == nil {
		return ""
	}
	return l.dbPath
}

// RecentStats holds deterministic quantitative health metrics over a telemetry waterline window
// for Go-level circuit-breaker gating in the Strategic Slow Brain.
type RecentStats struct {
	Turns             int64
	ObsOnly           int64
	Deaths            int64
	Damages           int64
	PFStuck           int64
	PFNoPath          int64
	MaxSameToolFail   int64
	PingPongReversals int64
	SpatialTrapped    bool
	SpatialPathDist   float64
	SpatialBBoxDiag   float64
	SpatialCenter     [3]int
	WaterDwellPct     int64
	SelfUndoOps       int64
	OverheadSelfCaps  int64
	StructMissing     int64
	Summary           string
}

func isCropOrSeedBlock(name string) bool {
	if name == "" {
		return false
	}
	if strings.Contains(name, "seed") || strings.Contains(name, "wheat") ||
		strings.Contains(name, "carrot") || strings.Contains(name, "potato") ||
		strings.Contains(name, "beetroot") || name == "nether_wart" ||
		name == "sugar_cane" || name == "sweet_berry_bush" || name == "cocoa" ||
		name == "melon_stem" || name == "pumpkin_stem" || name == "torchflower_crop" || name == "pitcher_crop" {
		return true
	}
	return false
}

// SevereAnomaly reports whether deterministic quantitative metrics justify a hard todo reset
// (thresholds dynamically loaded from policy.Get().Planner so they can be hot-tuned via config.json).
func (s RecentStats) SevereAnomaly() (bool, string) {
	p := policy.Get().Planner
	// Deaths are review input, not a hard todo-reset trigger: the slow brain keeps long-horizon
	// project todos across deaths and decides adjustments from the world/death digest instead.
	if s.PFStuck+s.PFNoPath >= int64(p.AnomalyPathFails) {
		return true, fmt.Sprintf("stuck=%d,no_path=%d", s.PFStuck, s.PFNoPath)
	}
	if s.Turns >= int64(p.AnomalyObsMinTurns) && float64(s.ObsOnly)/float64(s.Turns) >= p.AnomalyObsRatio {
		return true, fmt.Sprintf("obs_only=%d/%d", s.ObsOnly, s.Turns)
	}
	if s.MaxSameToolFail >= int64(p.AnomalySameToolFails) {
		return true, fmt.Sprintf("max_same_tool_fail=%d", s.MaxSameToolFail)
	}
	if s.OverheadSelfCaps >= 2 {
		return true, fmt.Sprintf("overhead_self_cap=%d", s.OverheadSelfCaps)
	}
	if s.SelfUndoOps >= 3 {
		return true, fmt.Sprintf("self_undo_blocks=%d", s.SelfUndoOps)
	}
	if s.SpatialTrapped && s.PingPongReversals >= 3 {
		return true, fmt.Sprintf("spatial_spin=%.0fm/%.1fm@%v", s.SpatialPathDist, s.SpatialBBoxDiag, s.SpatialCenter)
	}
	return false, ""
}

// QueryRecentStats queries telemetry.db (read-only WAL snapshot) strictly AFTER `sinceMs`
// (persisted waterline) and scoped to `curDim` for dimension-sensitive failure signals,
// returning both structured counters for Go hard-gating and a compact summary for Slow Brain.
func QueryRecentStats(sinceMs int64, curDim string) RecentStats {
	var st RecentStats
	dbPath := DBPath()
	if dbPath == "" || sinceMs <= 0 {
		return st
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro&_busy_timeout=2000")
	if err != nil {
		return st
	}
	defer db.Close()

	nowMs := time.Now().UnixMilli()
	winSec := (nowMs - sinceMs) / 1000
	if winSec < 1 {
		winSec = 1
	}
	var parts []string
	parts = append(parts, fmt.Sprintf("统计窗口：近%d秒（已过滤更早/切维/已处理历史）", winSec))

	// 1. Brain efficiency & observe ratio
	var totalTok, cachedTok, avgMs int64
	_ = db.QueryRow(`
		SELECT COUNT(*), COALESCE(SUM(total_tok),0), COALESCE(SUM(cached_tok),0),
		       COALESCE(CAST(AVG(llm_ms) AS INTEGER),0),
		       COALESCE(SUM(CASE WHEN tools='observe' THEN 1 ELSE 0 END),0)
		FROM brain_turns WHERE ts_ms >= ?`, sinceMs).Scan(&st.Turns, &totalTok, &cachedTok, &avgMs, &st.ObsOnly)
	var comps int64
	_ = db.QueryRow(`SELECT COUNT(*) FROM compactions WHERE ts_ms >= ?`, sinceMs).Scan(&comps)
	if st.Turns > 0 {
		cachePct := 0.0
		if totalTok > 0 {
			cachePct = float64(cachedTok) * 100.0 / float64(totalTok)
		}
		obsPct := float64(st.ObsOnly) * 100.0 / float64(st.Turns)
		parts = append(parts, fmt.Sprintf("大脑：%d轮 | 均耗%dms | 缓存%.0f%% | 纯observe占比%.0f%% | 压缩%d次",
			st.Turns, avgMs, cachePct, obsPct, comps))
	}

	// 2. Survival (scoped to current dimension when curDim != "", with recency age)
	var lastDeathMs int64
	if curDim != "" {
		_ = db.QueryRow(`
			SELECT COALESCE(SUM(CASE WHEN kind='death' THEN 1 ELSE 0 END),0),
			       COALESCE(SUM(CASE WHEN kind='damage' THEN 1 ELSE 0 END),0),
			       COALESCE(MAX(CASE WHEN kind='death' THEN ts_ms ELSE 0 END),0)
			FROM vitals WHERE ts_ms >= ? AND (dim = ? OR dim = '')`, sinceMs, curDim).Scan(&st.Deaths, &st.Damages, &lastDeathMs)
	} else {
		_ = db.QueryRow(`
			SELECT COALESCE(SUM(CASE WHEN kind='death' THEN 1 ELSE 0 END),0),
			       COALESCE(SUM(CASE WHEN kind='damage' THEN 1 ELSE 0 END),0),
			       COALESCE(MAX(CASE WHEN kind='death' THEN ts_ms ELSE 0 END),0)
			FROM vitals WHERE ts_ms >= ?`, sinceMs).Scan(&st.Deaths, &st.Damages, &lastDeathMs)
	}
	if st.Deaths > 0 || st.Damages > 0 {
		var deathDetails []string
		if st.Deaths > 0 {
			q := `SELECT dim, reason, x, y, z, ts_ms FROM vitals WHERE ts_ms >= ? AND kind='death'`
			args := []any{sinceMs}
			if curDim != "" {
				q += ` AND (dim = ? OR dim = '')`
				args = append(args, curDim)
			}
			q += ` ORDER BY ts_ms DESC LIMIT 3`
			if rows, err := db.Query(q, args...); err == nil {
				for rows.Next() {
					var dim, reason string
					var x, y, z, ts int64
					if rows.Scan(&dim, &reason, &x, &y, &z, &ts) == nil {
						ageSec := (nowMs - ts) / 1000
						deathDetails = append(deathDetails, fmt.Sprintf("%s@%s[%d,%d,%d](%ds前)", reason, dim, x, y, z, ageSec))
					}
				}
				rows.Close()
			}
		}
		line := fmt.Sprintf("当前维度生存：死亡%d次 / 受伤%d次", st.Deaths, st.Damages)
		if len(deathDetails) > 0 {
			line += "（" + strings.Join(deathDetails, "; ") + "）"
		}
		parts = append(parts, line)
	}

	// 3. Pathfinding health (scoped to curDim)
	var pfTotal, pfOK int64
	if curDim != "" {
		_ = db.QueryRow(`
			SELECT COUNT(*), COALESCE(SUM(ok),0),
			       COALESCE(SUM(CASE WHEN reason='stuck' THEN 1 ELSE 0 END),0),
			       COALESCE(SUM(CASE WHEN reason='no_path' THEN 1 ELSE 0 END),0)
			FROM pathfinds WHERE ts_ms >= ? AND (dim = ? OR dim = '')`, sinceMs, curDim).Scan(&pfTotal, &pfOK, &st.PFStuck, &st.PFNoPath)
	} else {
		_ = db.QueryRow(`
			SELECT COUNT(*), COALESCE(SUM(ok),0),
			       COALESCE(SUM(CASE WHEN reason='stuck' THEN 1 ELSE 0 END),0),
			       COALESCE(SUM(CASE WHEN reason='no_path' THEN 1 ELSE 0 END),0)
			FROM pathfinds WHERE ts_ms >= ?`, sinceMs).Scan(&pfTotal, &pfOK, &st.PFStuck, &st.PFNoPath)
	}
	if pfTotal > 0 {
		parts = append(parts, fmt.Sprintf("当前维度寻路：%d次（成功%.0f%%, stuck=%d, no_path=%d）",
			pfTotal, float64(pfOK)*100.0/float64(pfTotal), st.PFStuck, st.PFNoPath))
	}

	// 4. Top failing tools (scoped to curDim)
	{
		q := `SELECT tool, reason, COUNT(*) AS cnt FROM tool_calls WHERE ts_ms >= ? AND ok = 0`
		args := []any{sinceMs}
		if curDim != "" {
			q += ` AND (dim = ? OR dim = '')`
			args = append(args, curDim)
		}
		q += ` GROUP BY tool, reason ORDER BY cnt DESC LIMIT 4`
		if rows, err := db.Query(q, args...); err == nil {
			var fails []string
			for rows.Next() {
				var tool, reason string
				var cnt int64
				if rows.Scan(&tool, &reason, &cnt) == nil {
					if cnt > st.MaxSameToolFail {
						st.MaxSameToolFail = cnt
					}
					if reason == "" {
						reason = "fail"
					}
					fails = append(fails, fmt.Sprintf("%s(%s)×%d", tool, reason, cnt))
				}
			}
			rows.Close()
			if len(fails) > 0 {
				parts = append(parts, "高频失败工具："+strings.Join(fails, ", "))
			}
		}
	}

	// 5. Spatial & coordinate correlation (motion_vectors + block_ops + progress/struct_events + chunk_vectors)
	{
		type mvSeg struct {
			ts                     int64
			x0, y0, z0, x1, y1, z1 float64
			dx, dy, dz             float64
			onWater                int
			taskKind               string
		}
		mvQ := `SELECT ts_ms, x0, y0, z0, x1, y1, z1, dx, dy, dz, on_water, task_kind FROM motion_vectors WHERE ts_ms >= ?`
		mvArgs := []any{sinceMs}
		if curDim != "" {
			mvQ += ` AND (dim = ? OR dim = '')`
			mvArgs = append(mvArgs, curDim)
		}
		mvQ += ` ORDER BY id ASC`
		var segs []mvSeg
		if rows, err := db.Query(mvQ, mvArgs...); err == nil {
			for rows.Next() {
				var s mvSeg
				if rows.Scan(&s.ts, &s.x0, &s.y0, &s.z0, &s.x1, &s.y1, &s.z1, &s.dx, &s.dy, &s.dz, &s.onWater, &s.taskKind) == nil {
					segs = append(segs, s)
				}
			}
			rows.Close()
		}
		if len(segs) > 0 {
			waterSegs := 0
			for i, s := range segs {
				if s.onWater != 0 && s.taskKind != "fish" {
					waterSegs++
				}
				if i > 0 && s.ts-segs[i-1].ts <= 15000 {
					a := segs[i-1]
					la := math.Sqrt(a.dx*a.dx + a.dy*a.dy + a.dz*a.dz)
					lb := math.Sqrt(s.dx*s.dx + s.dy*s.dy + s.dz*s.dz)
					if la >= 1.5 && lb >= 1.5 {
						cos := (a.dx*s.dx + a.dy*s.dy + a.dz*s.dz) / (la * lb)
						if cos < -0.7 {
							st.PingPongReversals++
						}
					}
				}
			}
			if len(segs) >= 6 {
				st.WaterDwellPct = int64(waterSegs * 100 / len(segs))
				tail := segs
				if len(tail) > 12 {
					tail = tail[len(tail)-12:]
				}
				minX, maxX := tail[0].x0, tail[0].x0
				minY, maxY := tail[0].y0, tail[0].y0
				minZ, maxZ := tail[0].z0, tail[0].z0
				pathDist := 0.0
				expandPt := func(x, y, z float64) {
					if x < minX {
						minX = x
					}
					if x > maxX {
						maxX = x
					}
					if y < minY {
						minY = y
					}
					if y > maxY {
						maxY = y
					}
					if z < minZ {
						minZ = z
					}
					if z > maxZ {
						maxZ = z
					}
				}
				for _, s := range tail {
					expandPt(s.x0, s.y0, s.z0)
					expandPt(s.x1, s.y1, s.z1)
					pathDist += math.Sqrt(s.dx*s.dx + s.dy*s.dy + s.dz*s.dz)
				}
				bx, by, bz := maxX-minX, maxY-minY, maxZ-minZ
				diag := math.Sqrt(bx*bx + by*by + bz*bz)
				if pathDist >= 16.0 && diag <= 5.0 {
					st.SpatialTrapped = true
					st.SpatialPathDist = math.Round(pathDist*10) / 10
					st.SpatialBBoxDiag = math.Round(diag*10) / 10
					st.SpatialCenter = [3]int{
						int(math.Round((minX + maxX) * 0.5)),
						int(math.Round((minY + maxY) * 0.5)),
						int(math.Round((minZ + maxZ) * 0.5)),
					}
				}
			}
		}

		boQ := `SELECT ts_ms, op, x, y, z, px, py, pz, block, ctx FROM block_ops WHERE ts_ms >= ? AND ok = 1`
		boArgs := []any{sinceMs}
		if curDim != "" {
			boQ += ` AND (dim = ? OR dim = '')`
			boArgs = append(boArgs, curDim)
		}
		boQ += ` ORDER BY id ASC`
		type prevOp struct {
			ts    int64
			op    string
			block string
		}
		coordHist := make(map[[3]int]prevOp)
		if rows, err := db.Query(boQ, boArgs...); err == nil {
			for rows.Next() {
				var ts int64
				var op, blk, ctxName string
				var x, y, z, px, py, pz int
				if rows.Scan(&ts, &op, &x, &y, &z, &px, &py, &pz, &blk, &ctxName) == nil {
					if op == "place" && (px != 0 || py != 0 || pz != 0) &&
						x == px && z == pz && y >= py+2 && !strings.HasPrefix(ctxName, "use:canopy") {
						st.OverheadSelfCaps++
					}
					key := [3]int{x, y, z}
					if prev, exists := coordHist[key]; exists && prev.op != op && ts-prev.ts <= 180000 {
						if !isCropOrSeedBlock(blk) && !isCropOrSeedBlock(prev.block) {
							st.SelfUndoOps++
							delete(coordHist, key)
							continue
						}
					}
					coordHist[key] = prevOp{ts: ts, op: op, block: blk}
				}
			}
			rows.Close()
		}

		progQ := `SELECT struct_missing FROM progress WHERE ts_ms >= ?`
		progArgs := []any{sinceMs}
		if curDim != "" {
			progQ += ` AND (dim = ? OR dim = '')`
			progArgs = append(progArgs, curDim)
		}
		progQ += ` ORDER BY id DESC LIMIT 1`
		_ = db.QueryRow(progQ, progArgs...).Scan(&st.StructMissing)

		var spatialNotes []string
		if st.SpatialTrapped {
			spatialNotes = append(spatialNotes, fmt.Sprintf("局部空转(走了%.0fm仍困在%.1fm包盒@%v)", st.SpatialPathDist, st.SpatialBBoxDiag, st.SpatialCenter))
		}
		if st.PingPongReversals > 0 {
			spatialNotes = append(spatialNotes, fmt.Sprintf("折返震荡%d次", st.PingPongReversals))
		}
		if st.SelfUndoOps > 0 {
			spatialNotes = append(spatialNotes, fmt.Sprintf("同坐标自放自挖%d次", st.SelfUndoOps))
		}
		if st.OverheadSelfCaps > 0 {
			spatialNotes = append(spatialNotes, fmt.Sprintf("头顶自封%d次", st.OverheadSelfCaps))
		}
		if st.WaterDwellPct >= 50 {
			spatialNotes = append(spatialNotes, fmt.Sprintf("水面滞留%d%%", st.WaterDwellPct))
		}
		if st.StructMissing > 0 {
			spatialNotes = append(spatialNotes, fmt.Sprintf("已登记建筑缺损%d格", st.StructMissing))
		}
		if len(spatialNotes) > 0 {
			parts = append(parts, "空间坐标相关性异常："+strings.Join(spatialNotes, " | "))
		}
	}

	// 6. RL trace & goal planner stats
	var rlAuto, rlExpert int64
	_ = db.QueryRow(`
		SELECT COALESCE(SUM(CASE WHEN source='auto' THEN 1 ELSE 0 END),0),
		       COALESCE(SUM(CASE WHEN source='brain_expert' THEN 1 ELSE 0 END),0)
		FROM rl_traces WHERE ts_ms >= ?`, sinceMs).Scan(&rlAuto, &rlExpert)
	if rlAuto+rlExpert > 0 {
		parts = append(parts, fmt.Sprintf("中脑采样：auto=%d条, brain_expert=%d条", rlAuto, rlExpert))
	}

	st.Summary = strings.Join(parts, "\n")
	return st
}

// Close flushes pending records, checkpoints WAL, and shuts down the background writer.
func Close() {
	globalMu.Lock()
	old := global
	global = nil
	globalMu.Unlock()
	if old != nil {
		old.close()
	}
}

// Emit asynchronously records a structured telemetry event into its strongly-typed SQLite table.
// It NEVER blocks the caller.
func Emit(event string, fields map[string]any) {
	globalMu.RLock()
	l := global
	globalMu.RUnlock()
	if l == nil || event == "" {
		return
	}
	cp := make(map[string]any, len(fields))
	for k, v := range fields {
		cp[k] = v
	}
	l.enqueue(rawEvent{
		tsMs:   time.Now().UnixMilli(),
		event:  event,
		fields: cp,
	})
}

// EmitRLTrace asynchronously records a binary float32[36] observation transition into rl_traces.
func EmitRLTrace(source, dim string, obs [ObsVecDim]float32, action string, reward float32, ok bool, durMs int64) {
	EmitRLTraceFull(RLTraceRecord{
		Source:   source,
		Dim:      dim,
		ChosenBy: source,
		Obs:      obs,
		Action:   action,
		Reward:   reward,
		OK:       ok,
		DurMs:    durMs,
	})
}

// EmitRLTraceFull asynchronously records a complete versioned MDP transition into rl_traces.
func EmitRLTraceFull(rec RLTraceRecord) {
	globalMu.RLock()
	l := global
	globalMu.RUnlock()
	if l == nil || rec.Action == "" {
		return
	}
	if rec.Source == "" {
		rec.Source = "auto"
	}
	if rec.ChosenBy == "" {
		rec.ChosenBy = rec.Source
	}
	if rec.PolicyVer == "" {
		rec.PolicyVer = "moow-v2"
	}
	if rec.ObsSchemaVer == 0 {
		rec.ObsSchemaVer = ObsSchemaVer
	}
	if rec.ActionExecVer == 0 {
		rec.ActionExecVer = ActionExecVer
	}
	cp := rec
	l.enqueue(rawEvent{
		tsMs:  time.Now().UnixMilli(),
		event: "rl_trace",
		rl:    &cp,
	})
}

func migrateRLTracesColumns(db *sql.DB) {
	cols := []struct {
		name string
		def  string
	}{
		{"obs_schema_ver", "INTEGER NOT NULL DEFAULT 2"},
		{"action_exec_ver", "INTEGER NOT NULL DEFAULT 2"},
		{"policy_ver", "TEXT NOT NULL DEFAULT 'moow-v1'"},
		{"model", "TEXT NOT NULL DEFAULT ''"},
		{"episode_id", "TEXT NOT NULL DEFAULT ''"},
		{"chosen_by", "TEXT NOT NULL DEFAULT 'goap'"},
		{"valid_mask", "INTEGER NOT NULL DEFAULT 0"},
		{"next_obs_blob", "BLOB"},
		{"delta_inv_val", "REAL NOT NULL DEFAULT 0"},
		{"delta_y", "INTEGER NOT NULL DEFAULT 0"},
		{"delta_hp", "REAL NOT NULL DEFAULT 0"},
		{"done", "INTEGER NOT NULL DEFAULT 0"},
	}
	existing := make(map[string]bool)
	if rows, err := db.Query(`PRAGMA table_info(rl_traces)`); err == nil {
		for rows.Next() {
			var cid int
			var name, typ string
			var notnull, pk int
			var dflt any
			if rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk) == nil {
				existing[name] = true
			}
		}
		rows.Close()
	}
	for _, c := range cols {
		if !existing[c.name] {
			_, _ = db.Exec("ALTER TABLE rl_traces ADD COLUMN " + c.name + " " + c.def)
		}
	}
	_, _ = db.Exec("CREATE INDEX IF NOT EXISTS idx_rl_traces_ver ON rl_traces(obs_schema_ver, action_exec_ver)")
}

func (l *logger) enqueue(ev rawEvent) {
	l.closeMu.Lock()
	if l.closed {
		l.closeMu.Unlock()
		return
	}
	select {
	case l.ch <- ev:
	default:
		l.dropped.Add(1)
	}
	l.closeMu.Unlock()
}

// TruncateRunes trims s to at most n runes for bounded telemetry fields.
func TruncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func (l *logger) close() {
	l.closeMu.Lock()
	if l.closed {
		l.closeMu.Unlock()
		return
	}
	l.closed = true
	close(l.ch)
	l.closeMu.Unlock()
	<-l.done
}

func (l *logger) loop() {
	defer func() {
		_, _ = l.db.Exec("PRAGMA wal_checkpoint(TRUNCATE);")
		_ = l.db.Close()
		close(l.done)
	}()

	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	checkpointTicker := time.NewTicker(10 * time.Minute)
	defer checkpointTicker.Stop()
	pruneTicker := time.NewTicker(1 * time.Hour)
	defer pruneTicker.Stop()

	batch := make([]rawEvent, 0, maxBatchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		l.writeBatch(batch)
		batch = batch[:0]
	}

	for {
		select {
		case ev, ok := <-l.ch:
			if !ok {
				flush()
				return
			}
			batch = append(batch, ev)
			if len(batch) >= maxBatchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-checkpointTicker.C:
			flush()
			l.touchWorld()
			_, _ = l.db.Exec("PRAGMA wal_checkpoint(TRUNCATE);")
		case <-pruneTicker.C:
			flush()
			l.pruneOld()
			_, _ = l.db.Exec("PRAGMA wal_checkpoint(TRUNCATE);")
		}
	}
}

func (l *logger) pruneOld() {
	cutoff := time.Now().Add(-retentionDays * 24 * time.Hour).UnixMilli()
	tables := []string{
		"brain_turns", "tool_calls", "compactions", "vitals", "reflexes",
		"tasks", "chats", "pathfinds", "goal_decisions", "inv_evals",
		"auto_steps", "rl_traces", "lifecycles", "planner_runs", "misc_events",
		"block_ops", "progress", "struct_events", "chunk_vectors", "motion_vectors",
	}
	for _, tbl := range tables {
		_, _ = l.db.Exec("DELETE FROM "+tbl+" WHERE ts_ms < ?", cutoff)
	}
}

func (l *logger) writeBatch(batch []rawEvent) {
	tx, err := l.db.Begin()
	if err != nil {
		return
	}
	for i := range batch {
		l.insertOne(tx, &batch[i])
	}
	if err := tx.Commit(); err != nil {
		_ = tx.Rollback()
	}
}

func encodeObsBlob(obs [ObsVecDim]float32) []byte {
	b := make([]byte, ObsVecDim*4)
	for i := 0; i < ObsVecDim; i++ {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(obs[i]))
	}
	return b
}

func (l *logger) insertOne(tx *sql.Tx, ev *rawEvent) {
	if ev.rl != nil {
		r := ev.rl
		var nextBlob any
		if r.HasNextObs {
			nextBlob = encodeObsBlob(r.NextObs)
		}
		_, _ = tx.Exec(
			`INSERT INTO rl_traces(
				ts_ms,source,dim,obs_schema_ver,action_exec_ver,policy_ver,model,episode_id,
				chosen_by,valid_mask,obs_blob,next_obs_blob,action,reward,
				delta_inv_val,delta_y,delta_hp,done,ok,dur_ms,world_id
			) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			ev.tsMs, r.Source, r.Dim, r.ObsSchemaVer, r.ActionExecVer, r.PolicyVer, r.Model, r.EpisodeID,
			r.ChosenBy, r.ValidMask, encodeObsBlob(r.Obs), nextBlob, r.Action, r.Reward,
			r.DeltaInvVal, r.DeltaY, r.DeltaHP, boolToInt(r.Done), boolToInt(r.OK), r.DurMs, WorldID(),
		)
		return
	}
	f := ev.fields
	switch ev.event {
	case "brain_turn":
		toolsStr, toolsCnt := asJoinedStrings(f["tools"])
		remStr, _ := asJoinedStrings(f["reminders"])
		_, _ = tx.Exec(
			`INSERT INTO brain_turns(ts_ms,wake_reason,model,tools,tool_count,reply_len,prompt_tok,cached_tok,comp_tok,total_tok,llm_ms,ttft_ms,stream_ms,turn_cooldown_ms,observe_masked,reminders,history_len,finish_reason,effort,world_id)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			ev.tsMs, asStr(f["wake_reason"]), asStr(f["model"]), toolsStr, toolsCnt,
			asInt(f["reply_len"]), asInt(f["prompt_tok"]), asInt(f["cached_tok"]),
			asInt(f["comp_tok"]), asInt(f["total_tok"]), asInt(f["llm_ms"]),
			asInt(f["ttft_ms"]), asInt(f["stream_ms"]), asInt(f["turn_cooldown_ms"]),
			boolToInt(asBool(f["observe_masked"])), remStr, asInt(f["history_len"]),
			asStr(f["finish_reason"]), asStr(f["effort"]), WorldID(),
		)
	case "tool_call":
		x0, y0, z0 := asPos3(f["pos_before"])
		x1, y1, z1 := asPos3(f["pos_after"])
		outStr := asStr(f["out"])
		_, _ = tx.Exec(
			`INSERT INTO tool_calls(ts_ms,tool,desc,args,dur_ms,ok,reason,dup,dim,x0,y0,z0,x1,y1,z1,hp0,hp1,food,inv_used,out_len,out,world_id)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			ev.tsMs, asStr(f["tool"]), asStr(f["desc"]), asStr(f["args"]),
			asInt(f["dur_ms"]), boolToInt(asBoolDefault(f["ok"], true)),
			asStr(f["reason"]), boolToInt(asBool(f["dup"])), asStr(f["dim"]),
			x0, y0, z0, x1, y1, z1, asFloat(f["hp_before"]), asFloat(f["hp_after"]),
			asInt(f["food"]), asInt(f["inv_used"]), len(outStr), outStr, WorldID(),
		)
	case "compaction":
		_, _ = tx.Exec(
			`INSERT INTO compactions(ts_ms,before_msgs,real_user_cnt,summary_tok,latency_ms) VALUES(?,?,?,?,?)`,
			ev.tsMs, asInt(f["before_msgs"]), asInt(f["real_user_cnt"]),
			asInt(f["summary_tok"]), asInt(f["latency_ms"]),
		)
	case "vital":
		x, y, z := asPos3(f["pos"])
		_, _ = tx.Exec(
			`INSERT INTO vitals(ts_ms,kind,dim,x,y,z,vy,on_ground,below_blk,feet_blk,eye_blk,hp_before,hp_after,hp_delta,food,air,on_fire,reason,hostile_nearby,death_loop)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			ev.tsMs, asStr(f["kind"]), asStr(f["dim"]), x, y, z, asFloat(f["vy"]),
			boolToInt(asBool(f["on_ground"])), asStr(f["below_blk"]), asStr(f["feet_blk"]),
			asStr(f["eye_blk"]), asFloat(f["hp_before"]), asFloat(f["hp_after"]),
			asFloat(f["hp_delta"]), asInt(f["food"]), asInt(f["air"]),
			boolToInt(asBool(f["on_fire"])), asStr(f["reason"]),
			asStr(f["hostile_nearby"]), boolToInt(asBool(f["death_loop"])),
		)
	case "reflex":
		_, _ = tx.Exec(
			`INSERT INTO reflexes(ts_ms,level,msg) VALUES(?,?,?)`,
			ev.tsMs, asStr(f["level"]), asStr(f["msg"]),
		)
	case "task":
		invDelta := ""
		if v := f["inv_delta"]; v != nil {
			if b, err := json.Marshal(v); err == nil {
				invDelta = string(b)
			}
		}
		_, _ = tx.Exec(
			`INSERT INTO tasks(ts_ms,phase,task_id,kind,label,status,elapsed_sec,done_steps,total_steps,summary,inv_delta)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			ev.tsMs, asStr(f["phase"]), asStr(f["task_id"]), asStr(f["kind"]),
			asStr(f["label"]), asStr(f["status"]), asFloat(f["elapsed_sec"]),
			asInt(f["done_steps"]), asInt(f["total_steps"]), asStr(f["summary"]), invDelta,
		)
	case "chat":
		_, _ = tx.Exec(
			`INSERT INTO chats(ts_ms,dir,channel,sender,is_peer,urgent,text) VALUES(?,?,?,?,?,?,?)`,
			ev.tsMs, asStr(f["dir"]), asStr(f["channel"]), asStr(f["sender"]),
			boolToInt(asBool(f["is_peer"])), boolToInt(asBool(f["urgent"])), asStr(f["text"]),
		)
	case "pathfind":
		sx, sy, sz := asPos3(f["start"])
		gx, gy, gz := asPos3(f["goal"])
		_, _ = tx.Exec(
			`INSERT INTO pathfinds(ts_ms,dim,sx,sy,sz,gx,gy,gz,dist,moved,underground,ok,arrived,reason,replans,nodes_expanded,plan_ms,exec_ms,blocks_broken,blocks_placed)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			ev.tsMs, asStr(f["dim"]), sx, sy, sz, gx, gy, gz,
			asFloat(f["dist"]), asFloat(f["moved"]), boolToInt(asBool(f["underground"])),
			boolToInt(asBool(f["ok"])), boolToInt(asBool(f["arrived"])), asStr(f["reason"]),
			asInt(f["replans"]), asInt(f["nodes_expanded"]), asInt(f["plan_ms"]),
			asInt(f["exec_ms"]), asInt(f["blocks_broken"]), asInt(f["blocks_placed"]),
		)
	case "goal_decision":
		_, _ = tx.Exec(
			`INSERT INTO goal_decisions(ts_ms,kind,dim,target_block,expected_blocks,chosen_tool,steps,est_sec,saved_sec,ok,dur_ms,detail)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			ev.tsMs, asStr(f["kind"]), asStr(f["dim"]), asStr(f["target_block"]),
			asInt(f["expected_blocks"]), asStr(f["chosen_tool"]), asInt(f["steps"]),
			asFloat(f["est_sec"]), asFloat(f["saved_sec"]), boolToInt(asBool(f["ok"])),
			asInt(f["dur_ms"]), asStr(f["detail"]),
		)
	case "inv_eval":
		_, _ = tx.Exec(
			`INSERT INTO inv_evals(ts_ms,kind,dim,used_slots,stash_count,equip_count,drop_count,lowest_weight,detail)
			 VALUES(?,?,?,?,?,?,?,?,?)`,
			ev.tsMs, asStr(f["kind"]), asStr(f["dim"]), asInt(f["used_slots"]),
			asInt(f["stash_count"]), asInt(f["equip_count"]), asInt(f["drop_count"]),
			asFloat(f["lowest_weight"]), asStr(f["detail"]),
		)
	case "auto_step":
		x, y, z := asPos3(f["pos"])
		_, _ = tx.Exec(
			`INSERT INTO auto_steps(ts_ms,cycle,dim,x,y,z,hp,food,inv_used,underground,has_chest,rule_goal,rule_weight,nn_top_goal,nn_top_prob,chosen_goal,action,reward,dur_ms,focus)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			ev.tsMs, asInt(f["cycle"]), asStr(f["dim"]), x, y, z, asFloat(f["hp"]),
			asInt(f["food"]), asInt(f["inv_used"]), boolToInt(asBool(f["underground"])),
			boolToInt(asBool(f["has_chest"])), asStr(f["rule_goal"]), asFloat(f["rule_weight"]),
			asStr(f["nn_top_goal"]), asFloat(f["nn_top_prob"]), asStr(f["chosen_goal"]),
			asStr(f["action"]), asFloat(f["reward"]), asInt(f["dur_ms"]), asStr(f["focus"]),
		)
	case "block_op":
		x, y, z := asPos3(f["pos"])
		px, py, pz := asPos3(f["player_pos"])
		_, _ = tx.Exec(
			`INSERT INTO block_ops(ts_ms,op,dim,x,y,z,px,py,pz,block,ok,reason,home,structural,ctx,dur_ms) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			ev.tsMs, asStr(f["op"]), asStr(f["dim"]), x, y, z, px, py, pz, asStr(f["block"]),
			boolToInt(asBoolDefault(f["ok"], true)), asStr(f["reason"]), boolToInt(asBool(f["home"])),
			boolToInt(asBool(f["structural"])), asStr(f["ctx"]), asInt(f["dur_ms"]),
		)
	case "progress":
		x, y, z := asPos3(f["pos"])
		_, _ = tx.Exec(
			`INSERT INTO progress(ts_ms,build,dim,x,y,z,hp,food,inv_used,inv_value,pick_tier,edible,focus,stage,todo,task_kind,farmland,crops_mature,crops_growing,hydrated,structures,struct_total,struct_missing,chunks,pois,on_water,vec_chunks,vec_bytes,scan_done,scan_skip,supply_hits,supply_misses,hostile_dist,underground,is_night,world_id)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			ev.tsMs, asStr(f["build"]), asStr(f["dim"]), x, y, z, asFloat(f["hp"]), asInt(f["food"]),
			asInt(f["inv_used"]), asFloat(f["inv_value"]), asInt(f["pick_tier"]), asInt(f["edible"]),
			asStr(f["focus"]), asStr(f["stage"]), asStr(f["todo"]), asStr(f["task_kind"]),
			asInt(f["farmland"]), asInt(f["crops_mature"]), asInt(f["crops_growing"]), asInt(f["hydrated"]),
			asInt(f["structures"]), asInt(f["struct_total"]), asInt(f["struct_missing"]),
			asInt(f["chunks"]), asInt(f["pois"]), boolToInt(asBool(f["on_water"])),
			asInt(f["vec_chunks"]), asInt(f["vec_bytes"]), asInt(f["scan_done"]), asInt(f["scan_skip"]),
			asInt(f["supply_hits"]), asInt(f["supply_misses"]), asFloat(f["hostile_dist"]),
			boolToInt(asBool(f["underground"])), boolToInt(asBool(f["is_night"])), WorldID(),
		)
	case "struct_event":
		_, _ = tx.Exec(
			`INSERT INTO struct_events(ts_ms,kind,sid,skind,total,missing,done,remaining,dur_ms,detail) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			ev.tsMs, asStr(f["kind"]), asStr(f["sid"]), asStr(f["skind"]), asInt(f["total"]), asInt(f["missing"]),
			asInt(f["done"]), asInt(f["remaining"]), asInt(f["dur_ms"]), asStr(f["detail"]),
		)
	case "chunk_vector":
		featVec, _ := f["feat_vec"].([]byte)
		if featVec == nil {
			featVec = []byte{}
		}
		vecBlob, _ := f["vec_blob"].([]byte)
		if vecBlob == nil {
			vecBlob = []byte{}
		}
		_, _ = tx.Exec(
			`INSERT INTO chunk_vectors(ts_ms,dim,cx,cz,digest,prev_digest,trigger,leaves,max_err,class_mask,feat_vec,vec_blob)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			ev.tsMs, asStr(f["dim"]), asInt(f["cx"]), asInt(f["cz"]),
			asInt(f["digest"]), asInt(f["prev_digest"]), asStr(f["trigger"]),
			asInt(f["leaves"]), asInt(f["max_err"]), asInt(f["class_mask"]),
			featVec, vecBlob,
		)
	case "motion_vector":
		_, _ = tx.Exec(
			`INSERT INTO motion_vectors(ts_ms,dim,x0,y0,z0,x1,y1,z1,dx,dy,dz,speed_mps,on_water,underground,is_night,hostile_dist,task_kind)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			ev.tsMs, asStr(f["dim"]),
			asFloat(f["x0"]), asFloat(f["y0"]), asFloat(f["z0"]),
			asFloat(f["x1"]), asFloat(f["y1"]), asFloat(f["z1"]),
			asFloat(f["dx"]), asFloat(f["dy"]), asFloat(f["dz"]),
			asFloat(f["speed_mps"]), boolToInt(asBool(f["on_water"])),
			boolToInt(asBool(f["underground"])), boolToInt(asBool(f["is_night"])),
			asFloat(f["hostile_dist"]), asStr(f["task_kind"]),
		)
	case "lifecycle":
		_, _ = tx.Exec(
			`INSERT INTO lifecycles(ts_ms,kind,username,model,detail) VALUES(?,?,?,?,?)`,
			ev.tsMs, asStr(f["kind"]), asStr(f["username"]), asStr(f["model"]), asStr(f["detail"]),
		)
	case "planner_run":
		_, _ = tx.Exec(
			`INSERT INTO planner_runs(ts_ms,model,effort,ok,finish_reason,latency_ms,prompt_tok,comp_tok,stage,strategy,reset_todos,err)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			ev.tsMs, asStr(f["model"]), asStr(f["effort"]), boolToInt(asBool(f["ok"])),
			asStr(f["finish_reason"]), asInt(f["latency_ms"]), asInt(f["prompt_tok"]),
			asInt(f["comp_tok"]), asStr(f["stage"]), asStr(f["strategy"]),
			boolToInt(asBool(f["reset_todos"])), asStr(f["err"]),
		)
	default:
		b, err := json.Marshal(f)
		if err != nil {
			b = []byte("{}")
		}
		_, _ = tx.Exec(`INSERT INTO misc_events(ts_ms,event,payload) VALUES(?,?,?)`, ev.tsMs, ev.event, b)
	}
}

func addColumnIfMissing(db *sql.DB, table, col, def string) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return
	}
	has := false
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt any
		if rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk) == nil && name == col {
			has = true
		}
	}
	rows.Close()
	if !has {
		_, _ = db.Exec("ALTER TABLE " + table + " ADD COLUMN " + col + " " + def)
	}
}

// BuildVersion identifies the running binary (vcs revision [+dirty]) so analytics can compare versions.
func BuildVersion() string {
	buildVerOnce.Do(func() {
		buildVer = "dev"
		if bi, ok := debug.ReadBuildInfo(); ok {
			rev, dirty := "", ""
			for _, kv := range bi.Settings {
				switch kv.Key {
				case "vcs.revision":
					rev = kv.Value
				case "vcs.modified":
					if kv.Value == "true" {
						dirty = "+dirty"
					}
				}
			}
			if len(rev) >= 8 {
				buildVer = rev[:8] + dirty
			}
		}
	})
	return buildVer
}

var (
	buildVerOnce sync.Once
	buildVer     string
)

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func asStr(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case fmt.Stringer:
		return x.String()
	default:
		return fmt.Sprintf("%v", x)
	}
}

func asJoinedStrings(v any) (string, int) {
	if v == nil {
		return "", 0
	}
	switch x := v.(type) {
	case []string:
		return strings.Join(x, ","), len(x)
	case string:
		if x == "" {
			return "", 0
		}
		return x, 1
	default:
		s := asStr(v)
		if s == "" {
			return "", 0
		}
		return s, 1
	}
}

func asBool(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

func asBoolDefault(v any, def bool) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return def
}

func asInt(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int32:
		return int64(x)
	case int64:
		return x
	case uint:
		return int64(x)
	case uint32:
		return int64(x)
	case uint64:
		return int64(x)
	case float32:
		return int64(x)
	case float64:
		return int64(x)
	default:
		return 0
	}
}

func asFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int32:
		return float64(x)
	case int64:
		return float64(x)
	default:
		return 0
	}
}

func asPos3(v any) (int64, int64, int64) {
	switch p := v.(type) {
	case [3]int:
		return int64(p[0]), int64(p[1]), int64(p[2])
	case []int:
		if len(p) >= 3 {
			return int64(p[0]), int64(p[1]), int64(p[2])
		}
	case [3]int64:
		return p[0], p[1], p[2]
	}
	return 0, 0, 0
}
