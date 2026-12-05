package store

import (
	"bytes"
	"context"
	"testing"
)

func TestSessionTree_BranchingForkCloneAndPiJSONL(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertSession(ctx, SessionRecord{ID: "s1", WorkingDir: "/repo", State: "idle"}); err != nil {
		t.Fatal(err)
	}

	// Root -> A1 -> A2
	_ = st.AppendMessage(ctx, MessageRecord{ID: "n1", SessionID: "s1", Role: "user", Content: `"start"`})
	_ = st.AppendMessage(ctx, MessageRecord{ID: "n2", SessionID: "s1", Role: "assistant", Content: `"branch A"`})

	// Switch back to n1 and add branch B: n1 -> n3
	if err := st.SwitchBranch(ctx, "s1", "n1", ""); err != nil {
		t.Fatal(err)
	}
	_ = st.AppendMessage(ctx, MessageRecord{ID: "n3", SessionID: "s1", Role: "assistant", Content: `"branch B"`, BranchLabel: "alt-approach"})

	branchB, err := st.LinearizeBranch(ctx, "s1", "")
	if err != nil || len(branchB) != 2 || branchB[0].ID != "n1" || branchB[1].ID != "n3" {
		t.Fatalf("unexpected branchB path: %+v err=%v", branchB, err)
	}

	tree, err := st.GetSessionTree(ctx, "s1")
	if err != nil || len(tree.Nodes) != 3 || tree.HeadNodeID != "n3" {
		t.Fatalf("unexpected tree: %+v err=%v", tree, err)
	}

	// Fork from branch A (n2) into new session s2
	forkedID, err := st.ForkSession(ctx, "s1", "n2", "s2")
	if err != nil || forkedID != "s2" {
		t.Fatalf("ForkSession failed: id=%q err=%v", forkedID, err)
	}
	forkedBranch, err := st.LinearizeBranch(ctx, "s2", "")
	if err != nil || len(forkedBranch) != 2 || forkedBranch[1].Content != `"branch A"` {
		t.Fatalf("unexpected forked branch: %+v err=%v", forkedBranch, err)
	}

	// Export Pi JSONL & re-import
	jsonl, err := st.ExportPiJSONL(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	importedID, err := st.ImportPiJSONL(ctx, "/repo2", "s3", bytes.NewReader(jsonl))
	if err != nil || importedID != "s3" {
		t.Fatalf("ImportPiJSONL failed: %q err=%v", importedID, err)
	}
	impTree, err := st.GetSessionTree(ctx, "s3")
	if err != nil || len(impTree.Nodes) != 3 {
		t.Fatalf("unexpected imported tree: %+v err=%v", impTree, err)
	}

	// Verify snapshot undo/redo pointers
	if err := st.RecordSnapshot(ctx, SnapshotRecord{
		SessionID:   "s1",
		NodeID:      "n3",
		PreTreeOID:  "aaa",
		PostTreeOID: "bbb",
	}); err != nil {
		t.Fatal(err)
	}
	popUndo, err := st.PopUndoSnapshot(ctx, "s1")
	if err != nil || popUndo.PreTreeOID != "aaa" {
		t.Fatalf("PopUndoSnapshot: %+v err=%v", popUndo, err)
	}
	sessAfterUndo, _ := st.GetSession(ctx, "s1")
	if sessAfterUndo.HeadNodeID != "n1" {
		t.Fatalf("expected head_node_id n1 after undo of n3, got %q", sessAfterUndo.HeadNodeID)
	}
	popRedo, err := st.PopRedoSnapshot(ctx, "s1")
	if err != nil || popRedo.PostTreeOID != "bbb" {
		t.Fatalf("PopRedoSnapshot: %+v err=%v", popRedo, err)
	}
	sessAfterRedo, _ := st.GetSession(ctx, "s1")
	if sessAfterRedo.HeadNodeID != "n3" {
		t.Fatalf("expected head_node_id n3 after redo, got %q", sessAfterRedo.HeadNodeID)
	}
}
