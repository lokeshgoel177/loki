package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// Store wraps SQLite persistence and artifact spilling for agentd.
type Store struct {
	db        *sql.DB
	artifacts *ArtifactStore
}

// SessionRecord mirrors a row in the sessions table.
type SessionRecord struct {
	ID         string
	WorkingDir string
	GitBranch  string
	State      string
	HeadNodeID string
	Metadata   string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// MessageRecord mirrors a row in the messages table.
type MessageRecord struct {
	ID          string
	SessionID   string
	ParentID    string
	BranchLabel string
	EntryType   string
	Role        string
	Content     string
	TokenCount  int
	CreatedAt   time.Time
}

// ToolCallRecord mirrors a row in the tool_calls table.
type ToolCallRecord struct {
	ID         string
	SessionID  string
	MessageID  string
	ToolName   string
	InputJSON  string
	OutputText string
	OutputRef  string
	Status     string
	ExitCode   int
	DurationMs int64
	CreatedAt  time.Time
}

// PermissionRecord mirrors a row in the permissions table.
type PermissionRecord struct {
	ID        string
	SessionID string
	ToolName  string
	Command   string
	Decision  string
	CreatedAt time.Time
}

// SnapshotRecord pairs a filesystem Git tree OID snapshot with a conversation node.
type SnapshotRecord struct {
	ID          string
	SessionID   string
	NodeID      string
	PreTreeOID  string
	PostTreeOID string
	Undone      bool
	CreatedAt   time.Time
}

// CompactionRecord mirrors a row in the compactions table.
type CompactionRecord struct {
	ID        string
	SessionID string
	Summary   string
	OldTokens int
	NewTokens int
	CreatedAt time.Time
}

// UsageRecord stores token and USD spend metrics for a single LLM call or turn.
type UsageRecord struct {
	ID              string
	SessionID       string
	Provider        string
	Model           string
	InputTokens     int
	OutputTokens    int
	CacheReadTokens int
	CacheWriteTokens int
	ThinkingTokens  int
	CostUSD         float64
	CreatedAt       time.Time
}

// ModelUsageSummary aggregates token and USD spend for one model.
type ModelUsageSummary struct {
	Provider        string  `json:"provider"`
	Model           string  `json:"model"`
	Calls           int     `json:"calls"`
	InputTokens     int     `json:"input_tokens"`
	OutputTokens    int     `json:"output_tokens"`
	CacheReadTokens int     `json:"cache_read_tokens"`
	ThinkingTokens  int     `json:"thinking_tokens"`
	TotalCostUSD    float64 `json:"total_cost_usd"`
}

// UsageStats summarizes aggregate token consumption and spend over a lookback window.
type UsageStats struct {
	Days            int                 `json:"days"`
	TotalCalls      int                 `json:"total_calls"`
	InputTokens     int                 `json:"input_tokens"`
	OutputTokens    int                 `json:"output_tokens"`
	CacheReadTokens int                 `json:"cache_read_tokens"`
	ThinkingTokens  int                 `json:"thinking_tokens"`
	TotalCostUSD    float64             `json:"total_cost_usd"`
	ByModel         []ModelUsageSummary `json:"by_model"`
}

// Open initializes the SQLite database at <lokiDir>/loki.db, configures WAL
// pragmas, and applies schema migrations.
func Open(lokiDir string) (*Store, error) {
	if err := os.MkdirAll(lokiDir, 0o755); err != nil {
		return nil, fmt.Errorf("store: mkdir %s: %w", lokiDir, err)
	}

	dbPath := filepath.Join(lokiDir, "loki.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite: %w", err)
	}

	// Single writer pool avoids SQLITE_BUSY under concurrent goroutines.
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA busy_timeout=5000;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("store: pragma %q: %w", p, err)
		}
	}

	if err := migrate(db); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &Store{
		db:        db,
		artifacts: NewArtifactStore(lokiDir),
	}, nil
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Artifacts returns the associated ArtifactStore.
func (s *Store) Artifacts() *ArtifactStore {
	return s.artifacts
}

func migrate(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS sessions (
			id TEXT PRIMARY KEY,
			working_dir TEXT NOT NULL,
			git_branch TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL,
			metadata TEXT NOT NULL DEFAULT '{}',
			created_at DATETIME NOT NULL,
			updated_at DATETIME NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS messages (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
			role TEXT NOT NULL,
			content TEXT NOT NULL,
			token_count INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS tool_calls (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
			message_id TEXT NOT NULL DEFAULT '',
			tool_name TEXT NOT NULL,
			input_json TEXT NOT NULL,
			output_text TEXT NOT NULL DEFAULT '',
			output_ref TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			exit_code INTEGER NOT NULL DEFAULT 0,
			duration_ms INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS permissions (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
			tool_name TEXT NOT NULL,
			command TEXT NOT NULL,
			decision TEXT NOT NULL,
			created_at DATETIME NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS compactions (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
			summary TEXT NOT NULL,
			old_tokens INTEGER NOT NULL,
			new_tokens INTEGER NOT NULL,
			created_at DATETIME NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS usage_records (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
			provider TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL,
			input_tokens INTEGER NOT NULL DEFAULT 0,
			output_tokens INTEGER NOT NULL DEFAULT 0,
			cache_read_tokens INTEGER NOT NULL DEFAULT 0,
			cache_write_tokens INTEGER NOT NULL DEFAULT 0,
			thinking_tokens INTEGER NOT NULL DEFAULT 0,
			cost_usd REAL NOT NULL DEFAULT 0,
			created_at DATETIME NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS snapshots (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
			node_id TEXT NOT NULL DEFAULT '',
			pre_tree_oid TEXT NOT NULL,
			post_tree_oid TEXT NOT NULL,
			undone INTEGER NOT NULL DEFAULT 0,
			created_at DATETIME NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_messages_session ON messages(session_id, created_at);`,
		`CREATE INDEX IF NOT EXISTS idx_tool_calls_session ON tool_calls(session_id, created_at);`,
		`CREATE INDEX IF NOT EXISTS idx_usage_created ON usage_records(created_at);`,
	}

	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("store: migrate: %w", err)
		}
	}

	// Idempotent Milestone 7.1 tree-DAG schema upgrades.
	upgrades := []struct {
		table string
		col   string
		ddl   string
	}{
		{"sessions", "head_node_id", `ALTER TABLE sessions ADD COLUMN head_node_id TEXT NOT NULL DEFAULT '';`},
		{"messages", "parent_id", `ALTER TABLE messages ADD COLUMN parent_id TEXT NOT NULL DEFAULT '';`},
		{"messages", "branch_label", `ALTER TABLE messages ADD COLUMN branch_label TEXT NOT NULL DEFAULT '';`},
		{"messages", "entry_type", `ALTER TABLE messages ADD COLUMN entry_type TEXT NOT NULL DEFAULT 'message';`},
	}
	for _, u := range upgrades {
		has, err := hasColumn(db, u.table, u.col)
		if err != nil {
			return fmt.Errorf("store: inspect %s.%s: %w", u.table, u.col, err)
		}
		if !has {
			if _, err := db.Exec(u.ddl); err != nil {
				return fmt.Errorf("store: upgrade %s.%s: %w", u.table, u.col, err)
			}
		}
	}
	return nil
}

func hasColumn(db *sql.DB, table, col string) (bool, error) {
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s);", table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid     int
			name    string
			typ     string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == col {
			return true, nil
		}
	}
	return false, rows.Err()
}

// UpsertSession inserts or updates a session row.
func (s *Store) UpsertSession(ctx context.Context, rec SessionRecord) error {
	now := time.Now().UTC()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = now
	}
	if rec.Metadata == "" {
		rec.Metadata = "{}"
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (id, working_dir, git_branch, state, metadata, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			working_dir = excluded.working_dir,
			git_branch = excluded.git_branch,
			state = excluded.state,
			metadata = excluded.metadata,
			updated_at = excluded.updated_at
	`, rec.ID, rec.WorkingDir, rec.GitBranch, rec.State, rec.Metadata, rec.CreatedAt, rec.UpdatedAt)
	return err
}

// GetSession retrieves a session by ID.
func (s *Store) GetSession(ctx context.Context, id string) (*SessionRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, working_dir, git_branch, state, head_node_id, metadata, created_at, updated_at
		FROM sessions WHERE id = ?
	`, id)

	var rec SessionRecord
	if err := row.Scan(&rec.ID, &rec.WorkingDir, &rec.GitBranch, &rec.State, &rec.HeadNodeID, &rec.Metadata, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
		return nil, err
	}
	return &rec, nil
}

// ListSessions returns sessions ordered by updated_at descending.
func (s *Store) ListSessions(ctx context.Context) ([]SessionRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, working_dir, git_branch, state, head_node_id, metadata, created_at, updated_at
		FROM sessions ORDER BY updated_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SessionRecord
	for rows.Next() {
		var rec SessionRecord
		if err := rows.Scan(&rec.ID, &rec.WorkingDir, &rec.GitBranch, &rec.State, &rec.HeadNodeID, &rec.Metadata, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// AppendMessage inserts a message tree node, linking ParentID to the current head_node_id
// if unset, and updates sessions.head_node_id to the newly inserted node.
func (s *Store) AppendMessage(ctx context.Context, rec MessageRecord) error {
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	if rec.EntryType == "" {
		rec.EntryType = "message"
	}
	if rec.ParentID == "" {
		var curHead string
		_ = s.db.QueryRowContext(ctx, `SELECT head_node_id FROM sessions WHERE id = ?`, rec.SessionID).Scan(&curHead)
		rec.ParentID = curHead
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO messages (id, session_id, parent_id, branch_label, entry_type, role, content, token_count, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, rec.ID, rec.SessionID, rec.ParentID, rec.BranchLabel, rec.EntryType, rec.Role, rec.Content, rec.TokenCount, rec.CreatedAt)
	if err != nil {
		return err
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE sessions SET head_node_id = ?, updated_at = ? WHERE id = ?`, rec.ID, time.Now().UTC(), rec.SessionID)
	return nil
}

// ListMessages returns all messages for a session in chronological order.
func (s *Store) ListMessages(ctx context.Context, sessionID string) ([]MessageRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, parent_id, branch_label, entry_type, role, content, token_count, created_at
		FROM messages WHERE session_id = ? ORDER BY created_at ASC, rowid ASC
	`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []MessageRecord
	for rows.Next() {
		var rec MessageRecord
		if err := rows.Scan(&rec.ID, &rec.SessionID, &rec.ParentID, &rec.BranchLabel, &rec.EntryType, &rec.Role, &rec.Content, &rec.TokenCount, &rec.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// SaveToolCall records a tool call, spilling OutputText > 64KB to the artifact disk store.
func (s *Store) SaveToolCall(ctx context.Context, rec ToolCallRecord) error {
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	if rec.OutputRef == "" && len(rec.OutputText) > ArtifactThresholdBytes {
		inline, ref, err := s.artifacts.MaybeSpill(rec.SessionID, rec.OutputText)
		if err != nil {
			return err
		}
		rec.OutputText = inline
		rec.OutputRef = ref
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO tool_calls (id, session_id, message_id, tool_name, input_json, output_text, output_ref, status, exit_code, duration_ms, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, rec.ID, rec.SessionID, rec.MessageID, rec.ToolName, rec.InputJSON, rec.OutputText, rec.OutputRef, rec.Status, rec.ExitCode, rec.DurationMs, rec.CreatedAt)
	return err
}

// SavePermission records a permission decision.
func (s *Store) SavePermission(ctx context.Context, rec PermissionRecord) error {
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO permissions (id, session_id, tool_name, command, decision, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, rec.ID, rec.SessionID, rec.ToolName, rec.Command, rec.Decision, rec.CreatedAt)
	return err
}

// SaveCompaction records a compaction event.
func (s *Store) SaveCompaction(ctx context.Context, rec CompactionRecord) error {
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO compactions (id, session_id, summary, old_tokens, new_tokens, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, rec.ID, rec.SessionID, rec.Summary, rec.OldTokens, rec.NewTokens, rec.CreatedAt)
	return err
}

// RecordUsage persists a token and USD cost entry for a model invocation.
func (s *Store) RecordUsage(ctx context.Context, rec UsageRecord) error {
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO usage_records (id, session_id, provider, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, thinking_tokens, cost_usd, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, rec.ID, rec.SessionID, rec.Provider, rec.Model, rec.InputTokens, rec.OutputTokens, rec.CacheReadTokens, rec.CacheWriteTokens, rec.ThinkingTokens, rec.CostUSD, rec.CreatedAt)
	return err
}

// GetUsageStats aggregates token and USD spend across all sessions within the trailing N days (0 = all time).
func (s *Store) GetUsageStats(ctx context.Context, days int) (*UsageStats, error) {
	stats := &UsageStats{Days: days}
	var args []any
	where := ""
	if days > 0 {
		where = " WHERE created_at >= ?"
		args = append(args, time.Now().UTC().Add(-time.Duration(days)*24*time.Hour))
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT provider, model, COUNT(*), COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
		       COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(thinking_tokens),0), COALESCE(SUM(cost_usd),0)
		FROM usage_records`+where+`
		GROUP BY provider, model
		ORDER BY SUM(cost_usd) DESC, model ASC
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var m ModelUsageSummary
		if err := rows.Scan(&m.Provider, &m.Model, &m.Calls, &m.InputTokens, &m.OutputTokens, &m.CacheReadTokens, &m.ThinkingTokens, &m.TotalCostUSD); err != nil {
			return nil, err
		}
		stats.TotalCalls += m.Calls
		stats.InputTokens += m.InputTokens
		stats.OutputTokens += m.OutputTokens
		stats.CacheReadTokens += m.CacheReadTokens
		stats.ThinkingTokens += m.ThinkingTokens
		stats.TotalCostUSD += m.TotalCostUSD
		stats.ByModel = append(stats.ByModel, m)
	}
	return stats, rows.Err()
}
