package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lokeshgoel177/loki/internal/agent"
	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/skills"
)

func TestMultiEdit_AtomicRollbackOnSecondMismatch(t *testing.T) {
	dir := t.TempDir()
	f1 := filepath.Join(dir, "one.txt")
	f2 := filepath.Join(dir, "two.txt")
	_ = os.WriteFile(f1, []byte("hello a\n"), 0o644)
	_ = os.WriteFile(f2, []byte("hello b\n"), 0o644)

	tool := NewMultiEditTool(dir)
	// First hunk valid, second hunk invalid -> f1 must NOT be modified.
	_, err := tool.Execute(context.Background(), json.RawMessage(`{
		"edits": [
			{"path": "one.txt", "old_string": "hello a", "new_string": "updated a"},
			{"path": "two.txt", "old_string": "MISSING", "new_string": "updated b"}
		]
	}`))
	if err == nil {
		t.Fatalf("expected error on missing hunk")
	}
	got1, _ := os.ReadFile(f1)
	if string(got1) != "hello a\n" {
		t.Fatalf("one.txt was modified despite failed transaction: %q", string(got1))
	}

	// Both valid -> both updated cleanly.
	out, err := tool.Execute(context.Background(), json.RawMessage(`{
		"edits": [
			{"path": "one.txt", "old_string": "hello a", "new_string": "updated a"},
			{"path": "two.txt", "old_string": "hello b", "new_string": "updated b"}
		]
	}`))
	if err != nil || !strings.Contains(out, "2 edits") {
		t.Fatalf("MultiEdit failed: out=%q err=%v", out, err)
	}
}

func TestWebFetch_WebSearch_Todo_Question_And_Formatter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/page") {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html><script>bad()</script><body><h1>Title</h1><p>Body text.</p></body></html>"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"AbstractText":"Go language","AbstractURL":"https://go.dev"}`))
	}))
	defer srv.Close()

	wf := NewWebFetchTool(srv.Client())
	res, err := wf.Execute(context.Background(), json.RawMessage(`{"url":"`+srv.URL+`/page"}`))
	if err != nil || !strings.Contains(res, "Body text.") || strings.Contains(res, "bad()") {
		t.Fatalf("WebFetch = %q err=%v", res, err)
	}

	ws := NewWebSearchTool(srv.Client())
	ws.endpoint = srv.URL
	sres, err := ws.Execute(context.Background(), json.RawMessage(`{"query":"golang"}`))
	if err != nil || !strings.Contains(sres, "Go language") {
		t.Fatalf("WebSearch = %q err=%v", sres, err)
	}

	broker := events.NewEventBroker()
	sub := broker.Subscribe("s", []string{"session.s1.>"})
	defer broker.Unsubscribe(sub.ID)

	ts := NewTodoStore("s1", broker)
	reg := NewExpandedRegistry(t.TempDir(), ts)
	wRes := reg.Execute(context.Background(), agent.ToolUseCall{
		ID:        "1",
		Name:      "todo_write",
		InputJSON: json.RawMessage(`{"todos":[{"id":"1","content":"Ship M8.2","status":"completed"}]}`),
	})
	if wRes.IsError {
		t.Fatalf("todo_write error: %s", wRes.Content)
	}
	rRes := reg.Execute(context.Background(), agent.ToolUseCall{ID: "2", Name: "todo_read"})
	if rRes.IsError || !strings.Contains(rRes.Content, "Ship M8.2") {
		t.Fatalf("todo_read = %+v", rRes)
	}

	// Verify PostWriteHook runs cleanly on go files when gofmt exists.
	dir := t.TempDir()
	goFile := filepath.Join(dir, "badfmt.go")
	_ = os.WriteFile(goFile, []byte("package main\nfunc main(){   println(1) }\n"), 0o644)
	fr := NewFormatterRunner("")
	msg := fr.FormatFile(context.Background(), goFile)
	if msg != "" && !strings.Contains(msg, "gofmt") {
		t.Fatalf("unexpected formatter feedback: %q", msg)
	}

	// Verify LoadSkillTool progressive loading
	skillDir := filepath.Join(dir, ".loki", "skills", "lint")
	_ = os.MkdirAll(skillDir, 0o755)
	_ = os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: lint\ndescription: Run linters\n---\nExecute golangci-lint.\n"), 0o644)
	sk := NewLoadSkillTool(skills.Discover(dir, dir, ""))
	sOut, err := sk.Execute(context.Background(), json.RawMessage(`{"name":"lint"}`))
	if err != nil || !strings.Contains(sOut, "Execute golangci-lint.") {
		t.Fatalf("LoadSkillTool = %q err=%v", sOut, err)
	}
}
