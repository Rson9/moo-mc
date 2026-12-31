package tools

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

// StateDB is the unified SQLite WAL storage & indexing engine for all agent-retrieved state:
//   - pois: clustered WITHOUT ROWID B-tree on (dim, x, y, z) + (dim, kind, inspected) secondary indexes
//   - poi_items: true inverted item -> chest coordinate index on (item, dim)
//   - world_facts, peers, marks, structures, structure_blocks, placed_blocks, todos
//
// It eliminates O(N) full-file JSON re-marshaling and O(N*M) linear JSON scans, and transparently
// migrates + deletes legacy *.json files on first open.
type StateDB struct {
	dir string
	db  *sql.DB
}

var (
	stateDBMu    sync.Mutex
	stateDBCache = make(map[string]*StateDB)
)

const stateSchemaSQL = `
CREATE TABLE IF NOT EXISTS pois (
	dim TEXT NOT NULL,
	x INTEGER NOT NULL,
	y INTEGER NOT NULL,
	z INTEGER NOT NULL,
	kind TEXT NOT NULL,
	block TEXT NOT NULL,
	inspected INTEGER NOT NULL DEFAULT 0,
	v0 INTEGER NOT NULL DEFAULT 0,
	v1 INTEGER NOT NULL DEFAULT 0,
	v2 INTEGER NOT NULL DEFAULT 0,
	v3 INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL DEFAULT 0,
	last_used_at INTEGER NOT NULL DEFAULT 0,
	access_count INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (dim, x, y, z)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_pois_dim_kind ON pois(dim, kind);
CREATE INDEX IF NOT EXISTS idx_pois_uninspected ON pois(dim, kind, inspected);

CREATE TABLE IF NOT EXISTS poi_items (
	dim TEXT NOT NULL,
	x INTEGER NOT NULL,
	y INTEGER NOT NULL,
	z INTEGER NOT NULL,
	item TEXT NOT NULL,
	count INTEGER NOT NULL,
	PRIMARY KEY (dim, x, y, z, item)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_poi_items_item ON poi_items(item, dim);

CREATE TABLE IF NOT EXISTS world_facts (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL,
	detail TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL DEFAULT 0
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS peers (
	key TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	dim TEXT NOT NULL DEFAULT '',
	x INTEGER NOT NULL DEFAULT 0,
	y INTEGER NOT NULL DEFAULT 0,
	z INTEGER NOT NULL DEFAULT 0,
	has_pos INTEGER NOT NULL DEFAULT 0,
	held_item TEXT NOT NULL DEFAULT '',
	food_tag TEXT NOT NULL DEFAULT '',
	ready INTEGER NOT NULL DEFAULT 0,
	intent TEXT NOT NULL DEFAULT '',
	last_chat TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL DEFAULT 0
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS marks (
	name TEXT PRIMARY KEY,
	x INTEGER NOT NULL,
	y INTEGER NOT NULL,
	z INTEGER NOT NULL,
	note TEXT NOT NULL DEFAULT '',
	ord INTEGER NOT NULL DEFAULT 0
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS structures (
	id TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	dim TEXT NOT NULL,
	created_at INTEGER NOT NULL DEFAULT 0
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS structure_blocks (
	struct_id TEXT NOT NULL,
	idx INTEGER NOT NULL,
	dim TEXT NOT NULL,
	x INTEGER NOT NULL,
	y INTEGER NOT NULL,
	z INTEGER NOT NULL,
	item TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL DEFAULT '',
	facing TEXT NOT NULL DEFAULT '',
	half TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (struct_id, idx)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_struct_blocks_pos ON structure_blocks(dim, x, y, z);

CREATE TABLE IF NOT EXISTS placed_blocks (
	dim TEXT NOT NULL,
	x INTEGER NOT NULL,
	y INTEGER NOT NULL,
	z INTEGER NOT NULL,
	PRIMARY KEY (dim, x, y, z)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS todos (
	idx INTEGER PRIMARY KEY,
	text TEXT NOT NULL,
	status TEXT NOT NULL
) WITHOUT ROWID;
`

func resolveStateDBPath(pathOrDir string) (dir, dbPath string) {
	p := strings.TrimSpace(pathOrDir)
	if p == "" {
		p = "/tmp/moo-agent-state.db"
	}
	ext := strings.ToLower(filepath.Ext(p))
	switch ext {
	case ".db", ".sqlite", ".sqlite3":
		dir = filepath.Dir(p)
		dbPath = p
	case ".json", ".bin":
		dir = filepath.Dir(p)
		dbPath = filepath.Join(dir, "state.db")
	default:
		dir = p
		dbPath = filepath.Join(dir, "state.db")
	}
	if abs, err := filepath.Abs(dbPath); err == nil {
		dbPath = abs
		dir = filepath.Dir(abs)
	}
	return dir, dbPath
}

// OpenStateDB opens (or reuses) the shared WAL SQLite StateDB for pathOrDir and runs
// one-time legacy JSON migration & cleanup if any legacy JSON files exist in dir.
func OpenStateDB(pathOrDir string) *StateDB {
	dir, dbPath := resolveStateDBPath(pathOrDir)

	stateDBMu.Lock()
	defer stateDBMu.Unlock()
	if existing, ok := stateDBCache[dbPath]; ok && existing != nil {
		return existing
	}
	_ = os.MkdirAll(dir, 0755)
	dsn := dbPath + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(67108864)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil
	}
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(2)
	if _, err := db.Exec(stateSchemaSQL); err != nil {
		_ = db.Close()
		return nil
	}
	s := &StateDB{dir: dir, db: db}
	s.migrateLegacyJSONFiles()
	stateDBCache[dbPath] = s
	return s
}

func (s *StateDB) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

func (s *StateDB) migrateLegacyJSONFiles() {
	if s == nil || s.db == nil || s.dir == "" {
		return
	}
	s.migrateWorldMemoryJSON(filepath.Join(s.dir, "world_memory.json"))
	s.migrateMarksJSON(filepath.Join(s.dir, "marks.json"))
	s.migrateStructuresJSON(filepath.Join(s.dir, "structures.json"))
	s.migratePlacedBlocksJSON(filepath.Join(s.dir, "placed_blocks.json"))
	s.migrateTodosJSON(filepath.Join(s.dir, "todos.json"))
}

func removeMigratedFile(path string) {
	_ = os.Remove(path)
	_ = os.Remove(path + ".tmp")
}

func (s *StateDB) migrateWorldMemoryJSON(jsonPath string) {
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		return
	}
	var f worldMemoryFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback() }()

	poiStmt, err := tx.Prepare(`INSERT OR REPLACE INTO pois (dim, x, y, z, kind, block, inspected, v0, v1, v2, v3, updated_at, last_used_at, access_count) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return
	}
	defer poiStmt.Close()

	itemStmt, err := tx.Prepare(`INSERT OR REPLACE INTO poi_items (dim, x, y, z, item, count) VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return
	}
	defer itemStmt.Close()

	for _, p := range f.POIs {
		k, _ := classifyPOIBlock(p.Block)
		if k == "" && len(p.Items) == 0 {
			continue
		}
		if k != "" && k != p.Kind && p.Kind == "village" {
			p.Kind = k
		}
		dim := normalizeDimName(p.Dim)
		inspected := 0
		if p.Inspected || len(p.Items) > 0 || (p.Kind == "chest" && p.AccessCount > 0) {
			inspected = 1
		}
		if _, err := poiStmt.Exec(dim, p.Pos[0], p.Pos[1], p.Pos[2], p.Kind, p.Block, inspected, p.Vec[0], p.Vec[1], p.Vec[2], p.Vec[3], p.UpdatedAt, p.LastUsedAt, p.AccessCount); err != nil {
			return
		}
		for item, cnt := range p.Items {
			if cnt > 0 && item != "" {
				if _, err := itemStmt.Exec(dim, p.Pos[0], p.Pos[1], p.Pos[2], item, cnt); err != nil {
					return
				}
			}
		}
	}
	for k, fact := range f.Facts {
		fk := strings.TrimSpace(fact.Key)
		if fk == "" {
			fk = strings.TrimSpace(k)
		}
		if fk == "" || fact.Value == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO world_facts (key, value, detail, updated_at) VALUES (?, ?, ?, ?)`, fk, fact.Value, fact.Detail, fact.UpdatedAt); err != nil {
			return
		}
	}
	for k, peer := range f.Peers {
		nk := strings.ToLower(strings.TrimSpace(k))
		if nk == "" {
			nk = strings.ToLower(strings.TrimSpace(peer.Name))
		}
		if nk == "" {
			continue
		}
		name := peer.Name
		if name == "" {
			name = nk
		}
		hasPos, ready := 0, 0
		if peer.HasPos {
			hasPos = 1
		}
		if peer.Ready {
			ready = 1
		}
		foodTag := ""
		if peer.Tags != nil {
			foodTag = peer.Tags["food"]
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO peers (key, name, dim, x, y, z, has_pos, held_item, food_tag, ready, intent, last_chat, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			nk, name, peer.Dim, peer.Pos[0], peer.Pos[1], peer.Pos[2], hasPos, peer.HeldItem, foodTag, ready, peer.Intent, peer.LastChat, peer.UpdatedAt); err != nil {
			return
		}
	}
	if tx.Commit() == nil {
		removeMigratedFile(jsonPath)
	}
}

func (s *StateDB) migrateMarksJSON(jsonPath string) {
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		return
	}
	var list []Mark
	if err := json.Unmarshal(raw, &list); err != nil {
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback() }()
	for i, m := range list {
		if m.Name == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO marks (name, x, y, z, note, ord) VALUES (?, ?, ?, ?, ?, ?)`, m.Name, m.Pos[0], m.Pos[1], m.Pos[2], m.Note, i); err != nil {
			return
		}
	}
	if tx.Commit() == nil {
		removeMigratedFile(jsonPath)
	}
}

func (s *StateDB) migrateStructuresJSON(jsonPath string) {
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		return
	}
	var list []*StructureRecord
	if err := json.Unmarshal(raw, &list); err != nil {
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback() }()
	for _, r := range list {
		if r == nil || r.ID == "" {
			continue
		}
		dim := normalizeDimName(r.Dim)
		if _, err := tx.Exec(`INSERT OR REPLACE INTO structures (id, kind, dim, created_at) VALUES (?, ?, ?, ?)`, r.ID, r.Kind, dim, r.CreatedAt); err != nil {
			return
		}
		_, _ = tx.Exec(`DELETE FROM structure_blocks WHERE struct_id = ?`, r.ID)
		for idx, b := range r.Blocks {
			if _, err := tx.Exec(`INSERT INTO structure_blocks (struct_id, idx, dim, x, y, z, item, kind, facing, half) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				r.ID, idx, dim, b.Pos[0], b.Pos[1], b.Pos[2], b.Item, b.Kind, b.Facing, b.Half); err != nil {
				return
			}
		}
	}
	if tx.Commit() == nil {
		removeMigratedFile(jsonPath)
	}
}

func (s *StateDB) migratePlacedBlocksJSON(jsonPath string) {
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		return
	}
	var rows []struct {
		Dim string `json:"dim"`
		Pos [3]int `json:"pos"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`INSERT OR IGNORE INTO placed_blocks (dim, x, y, z) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return
	}
	defer stmt.Close()
	for _, r := range rows {
		if _, err := stmt.Exec(normalizeDimName(r.Dim), r.Pos[0], r.Pos[1], r.Pos[2]); err != nil {
			return
		}
	}
	if tx.Commit() == nil {
		removeMigratedFile(jsonPath)
	}
}

func (s *StateDB) migrateTodosJSON(jsonPath string) {
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		return
	}
	var list []TodoItem
	if err := json.Unmarshal(raw, &list); err != nil {
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback() }()
	_, _ = tx.Exec(`DELETE FROM todos`)
	for i, it := range list {
		if i >= TodoLimit {
			break
		}
		if _, err := tx.Exec(`INSERT INTO todos (idx, text, status) VALUES (?, ?, ?)`, i, it.Text, it.Status); err != nil {
			return
		}
	}
	if tx.Commit() == nil {
		removeMigratedFile(jsonPath)
	}
}
