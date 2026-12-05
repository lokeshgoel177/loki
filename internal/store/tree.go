package store

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

// TreeNode represents a node in a session's branching conversation DAG.
type TreeNode struct {
	ID          string    `json:"id"`
	ParentID    string    `json:"parent_id,omitempty"`
	BranchLabel string    `json:"branch_label,omitempty"`
	EntryType   string    `json:"entry_type"`
	Role        string    `json:"role"`
	Preview     string    `json:"preview"`
	Depth       int       `json:"depth"`
	IsActive    bool      `json:"is_active"`
	CreatedAt   time.Time `json:"created_at"`
}

// SessionTree holds the full DAG topology and current active leaf pointer.
type SessionTree struct {
	SessionID  string     `json:"session_id"`
	HeadNodeID string     `json:"head_node_id"`
	Nodes      []TreeNode `json:"nodes"`
}

func newNodeID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("node-%x", b[:])
}

// GetSessionTree builds the ordered DAG view for a session.
func (s *Store) GetSessionTree(ctx context.Context, sessionID string) (*SessionTree, error) {
	sess, err := s.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	msgs, err := s.ListMessages(ctx, sessionID)
	if err != nil {
		return nil, err
	}

	byID := make(map[string]MessageRecord, len(msgs))
	children := make(map[string][]string)
	var roots []string
	for _, m := range msgs {
		byID[m.ID] = m
		if m.ParentID == "" {
			roots = append(roots, m.ID)
		} else {
			children[m.ParentID] = append(children[m.ParentID], m.ID)
		}
	}

	activePath := make(map[string]bool)
	for cur := sess.HeadNodeID; cur != ""; {
		activePath[cur] = true
		rec, ok := byID[cur]
		if !ok {
			break
		}
		cur = rec.ParentID
	}

	var ordered []TreeNode
	var walk func(id string, depth int)
	walk = func(id string, depth int) {
		m, ok := byID[id]
		if !ok {
			return
		}
		preview := m.Content
		if unq, err := unmarshalTextContent(preview); err == nil {
			preview = unq
		}
		preview = strings.ReplaceAll(strings.TrimSpace(preview), "\n", " ")
		if len(preview) > 72 {
			preview = preview[:69] + "..."
		}
		ordered = append(ordered, TreeNode{
			ID:          m.ID,
			ParentID:    m.ParentID,
			BranchLabel: m.BranchLabel,
			EntryType:   m.EntryType,
			Role:        m.Role,
			Preview:     preview,
			Depth:       depth,
			IsActive:    activePath[m.ID],
			CreatedAt:   m.CreatedAt,
		})
		for _, cid := range children[id] {
			walk(cid, depth+1)
		}
	}
	for _, r := range roots {
		walk(r, 0)
	}

	return &SessionTree{
		SessionID:  sessionID,
		HeadNodeID: sess.HeadNodeID,
		Nodes:      ordered,
	}, nil
}

func unmarshalTextContent(raw string) (string, error) {
	var str string
	if err := json.Unmarshal([]byte(raw), &str); err == nil {
		return str, nil
	}
	return "", fmt.Errorf("not json string")
}

// SwitchBranch moves sessions.head_node_id non-destructively to targetNodeID and
// optionally records a branch_summary node summarizing the abandoned branch.
func (s *Store) SwitchBranch(ctx context.Context, sessionID, targetNodeID, branchSummary string) error {
	if targetNodeID != "" {
		var exists int
		err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM messages WHERE session_id = ? AND id = ?`, sessionID, targetNodeID).Scan(&exists)
		if err != nil {
			return err
		}
		if exists == 0 {
			return fmt.Errorf("store: node %q not found in session %q", targetNodeID, sessionID)
		}
	}

	if _, err := s.db.ExecContext(ctx, `UPDATE sessions SET head_node_id = ?, updated_at = ? WHERE id = ?`, targetNodeID, time.Now().UTC(), sessionID); err != nil {
		return err
	}

	if strings.TrimSpace(branchSummary) != "" {
		return s.AppendMessage(ctx, MessageRecord{
			ID:        newNodeID(),
			SessionID: sessionID,
			ParentID:  targetNodeID,
			EntryType: "branch_summary",
			Role:      "system",
			Content:   branchSummary,
		})
	}
	return nil
}

// LinearizeBranch returns messages along the active ancestor chain root -> leafID.
func (s *Store) LinearizeBranch(ctx context.Context, sessionID, leafID string) ([]MessageRecord, error) {
	if leafID == "" {
		sess, err := s.GetSession(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		leafID = sess.HeadNodeID
	}
	msgs, err := s.ListMessages(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]MessageRecord, len(msgs))
	for _, m := range msgs {
		byID[m.ID] = m
	}

	if leafID == "" {
		return nil, nil
	}

	var reversed []MessageRecord
	visited := make(map[string]bool)
	for cur := leafID; cur != "" && !visited[cur]; {
		visited[cur] = true
		rec, ok := byID[cur]
		if !ok {
			break
		}
		reversed = append(reversed, rec)
		cur = rec.ParentID
	}

	out := make([]MessageRecord, len(reversed))
	for i := range reversed {
		out[i] = reversed[len(reversed)-1-i]
	}
	return out, nil
}

// ForkSession creates a new session initialized with the ancestor chain up to forkNodeID
// (or the current head_node_id when forkNodeID is empty).
func (s *Store) ForkSession(ctx context.Context, sourceSessionID, forkNodeID, newSessionID string) (string, error) {
	src, err := s.GetSession(ctx, sourceSessionID)
	if err != nil {
		return "", err
	}
	if newSessionID == "" {
		newSessionID = newNodeID()
	}
	branchMsgs, err := s.LinearizeBranch(ctx, sourceSessionID, forkNodeID)
	if err != nil {
		return "", err
	}

	if err := s.UpsertSession(ctx, SessionRecord{
		ID:         newSessionID,
		WorkingDir: src.WorkingDir,
		GitBranch:  src.GitBranch,
		State:      "idle",
		Metadata:   src.Metadata,
	}); err != nil {
		return "", err
	}

	prevID := ""
	for _, m := range branchMsgs {
		copiedID := newNodeID()
		if err := s.AppendMessage(ctx, MessageRecord{
			ID:          copiedID,
			SessionID:   newSessionID,
			ParentID:    prevID,
			BranchLabel: m.BranchLabel,
			EntryType:   m.EntryType,
			Role:        m.Role,
			Content:     m.Content,
			TokenCount:  m.TokenCount,
			CreatedAt:   m.CreatedAt,
		}); err != nil {
			return "", err
		}
		prevID = copiedID
	}
	return newSessionID, nil
}

type piJSONLHeader struct {
	Type      string `json:"type"`
	Version   int    `json:"version"`
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	Cwd       string `json:"cwd"`
}

type piJSONLEntry struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	ParentID  string `json:"parentId,omitempty"`
	Timestamp string `json:"timestamp"`
	Label     string `json:"label,omitempty"`
	Role      string `json:"role,omitempty"`
	Content   string `json:"content,omitempty"`
}

// ExportPiJSONL serializes a session tree into Pi v3 JSONL format.
func (s *Store) ExportPiJSONL(ctx context.Context, sessionID string) ([]byte, error) {
	sess, err := s.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	msgs, err := s.ListMessages(ctx, sessionID)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	hdr, _ := json.Marshal(piJSONLHeader{
		Type:      "session",
		Version:   3,
		ID:        sess.ID,
		Timestamp: sess.CreatedAt.UTC().Format(time.RFC3339Nano),
		Cwd:       sess.WorkingDir,
	})
	buf.Write(hdr)
	buf.WriteByte('\n')

	for _, m := range msgs {
		entryType := m.EntryType
		if entryType == "" {
			entryType = "message"
		}
		line, _ := json.Marshal(piJSONLEntry{
			Type:      entryType,
			ID:        m.ID,
			ParentID:  m.ParentID,
			Timestamp: m.CreatedAt.UTC().Format(time.RFC3339Nano),
			Label:     m.BranchLabel,
			Role:      m.Role,
			Content:   m.Content,
		})
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

// ImportPiJSONL imports a Pi v3 JSONL session file into SQLite and returns the session ID.
func (s *Store) ImportPiJSONL(ctx context.Context, workingDir, sessionID string, r io.Reader) (string, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	createdSession := false
	ensureSess := func(cwd, id string) error {
		if createdSession {
			return nil
		}
		if sessionID == "" {
			if id != "" {
				sessionID = id
			} else {
				sessionID = newNodeID()
			}
		}
		if workingDir == "" {
			workingDir = cwd
		}
		createdSession = true
		return s.UpsertSession(ctx, SessionRecord{
			ID:         sessionID,
			WorkingDir: workingDir,
			State:      "idle",
		})
	}

	idRemap := make(map[string]string)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var base struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(line), &base) != nil {
			continue
		}
		if base.Type == "session" {
			var hdr piJSONLHeader
			_ = json.Unmarshal([]byte(line), &hdr)
			if err := ensureSess(hdr.Cwd, hdr.ID); err != nil {
				return "", err
			}
			continue
		}

		if err := ensureSess("", ""); err != nil {
			return "", err
		}
		var entry piJSONLEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			return "", err
		}
		nid := entry.ID
		if nid == "" {
			nid = newNodeID()
		}
		// Scope imported node IDs cleanly under new session if needed.
		mappedID := sessionID + ":" + nid
		idRemap[nid] = mappedID
		parentID := ""
		if entry.ParentID != "" {
			if mappedParent, ok := idRemap[entry.ParentID]; ok {
				parentID = mappedParent
			} else {
				parentID = entry.ParentID
			}
		}
		ts := time.Now().UTC()
		if parsed, err := time.Parse(time.RFC3339Nano, entry.Timestamp); err == nil {
			ts = parsed
		}
		if err := s.AppendMessage(ctx, MessageRecord{
			ID:          mappedID,
			SessionID:   sessionID,
			ParentID:    parentID,
			BranchLabel: entry.Label,
			EntryType:   entry.Type,
			Role:        entry.Role,
			Content:     entry.Content,
			CreatedAt:   ts,
		}); err != nil {
			return "", err
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if err := ensureSess("", ""); err != nil {
		return "", err
	}
	return sessionID, nil
}

// RecordSnapshot persists pre/post workspace tree OIDs for atomic undo/redo.
func (s *Store) RecordSnapshot(ctx context.Context, rec SnapshotRecord) error {
	if rec.ID == "" {
		rec.ID = newNodeID()
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	undone := 0
	if rec.Undone {
		undone = 1
	}
	// Recording new forward work clears any previously undone redo tail.
	_, _ = s.db.ExecContext(ctx, `DELETE FROM snapshots WHERE session_id = ? AND undone = 1`, rec.SessionID)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO snapshots (id, session_id, node_id, pre_tree_oid, post_tree_oid, undone, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, rec.ID, rec.SessionID, rec.NodeID, rec.PreTreeOID, rec.PostTreeOID, undone, rec.CreatedAt)
	return err
}

// PopUndoSnapshot marks the most recent active snapshot as undone and returns it.
func (s *Store) PopUndoSnapshot(ctx context.Context, sessionID string) (*SnapshotRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, session_id, node_id, pre_tree_oid, post_tree_oid, undone, created_at
		FROM snapshots WHERE session_id = ? AND undone = 0
		ORDER BY created_at DESC, rowid DESC LIMIT 1
	`, sessionID)
	var rec SnapshotRecord
	var undoneInt int
	if err := row.Scan(&rec.ID, &rec.SessionID, &rec.NodeID, &rec.PreTreeOID, &rec.PostTreeOID, &undoneInt, &rec.CreatedAt); err != nil {
		return nil, err
	}
	rec.Undone = undoneInt != 0
	if _, err := s.db.ExecContext(ctx, `UPDATE snapshots SET undone = 1 WHERE id = ?`, rec.ID); err != nil {
		return nil, err
	}
	if rec.NodeID != "" {
		var parentID string
		_ = s.db.QueryRowContext(ctx, `SELECT parent_id FROM messages WHERE id = ?`, rec.NodeID).Scan(&parentID)
		_, _ = s.db.ExecContext(ctx, `UPDATE sessions SET head_node_id = ?, updated_at = ? WHERE id = ?`, parentID, time.Now().UTC(), sessionID)
	}
	return &rec, nil
}

// PopRedoSnapshot marks the oldest undone snapshot as active again and returns it.
func (s *Store) PopRedoSnapshot(ctx context.Context, sessionID string) (*SnapshotRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, session_id, node_id, pre_tree_oid, post_tree_oid, undone, created_at
		FROM snapshots WHERE session_id = ? AND undone = 1
		ORDER BY created_at ASC, rowid ASC LIMIT 1
	`, sessionID)
	var rec SnapshotRecord
	var undoneInt int
	if err := row.Scan(&rec.ID, &rec.SessionID, &rec.NodeID, &rec.PreTreeOID, &rec.PostTreeOID, &undoneInt, &rec.CreatedAt); err != nil {
		return nil, err
	}
	rec.Undone = undoneInt != 0
	if _, err := s.db.ExecContext(ctx, `UPDATE snapshots SET undone = 0 WHERE id = ?`, rec.ID); err != nil {
		return nil, err
	}
	if rec.NodeID != "" {
		_, _ = s.db.ExecContext(ctx, `UPDATE sessions SET head_node_id = ?, updated_at = ? WHERE id = ?`, rec.NodeID, time.Now().UTC(), sessionID)
	}
	return &rec, nil
}

// LatestSnapshot returns the newest non-undone snapshot for a session.
func (s *Store) LatestSnapshot(ctx context.Context, sessionID string) (*SnapshotRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, session_id, node_id, pre_tree_oid, post_tree_oid, undone, created_at
		FROM snapshots WHERE session_id = ? AND undone = 0
		ORDER BY created_at DESC, rowid DESC LIMIT 1
	`, sessionID)
	var rec SnapshotRecord
	var undoneInt int
	if err := row.Scan(&rec.ID, &rec.SessionID, &rec.NodeID, &rec.PreTreeOID, &rec.PostTreeOID, &undoneInt, &rec.CreatedAt); err != nil {
		return nil, err
	}
	rec.Undone = undoneInt != 0
	return &rec, nil
}
