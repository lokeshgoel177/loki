package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type fakeDriver struct {
	prompts []string
}

func (f *fakeDriver) CreateSession(context.Context, string) (string, error) { return "s-rpc-1", nil }
func (f *fakeDriver) Prompt(_ context.Context, _, text, mode string) error {
	f.prompts = append(f.prompts, mode+":"+text)
	return nil
}
func (f *fakeDriver) Abort(context.Context, string) error                { return nil }
func (f *fakeDriver) Compact(context.Context, string, string) error      { return nil }
func (f *fakeDriver) SwitchBranch(context.Context, string, string) error { return nil }
func (f *fakeDriver) GetState(context.Context, string) (any, error) {
	return map[string]string{"state": "idle"}, nil
}

func TestServeNDJSON_PiCommands(t *testing.T) {
	in := strings.Join([]string{
		`{"id":"1","type":"new_session","cwd":"/repo"}`,
		`{"id":"2","type":"prompt","message":"write tests"}`,
		`{"id":"3","type":"steer","message":"focus on edge cases"}`,
		`{"id":"4","type":"follow_up","message":"commit cleanly"}`,
		`{"id":"5","type":"get_state"}`,
	}, "\n")
	var out bytes.Buffer
	drv := &fakeDriver{}
	if err := ServeNDJSON(context.Background(), strings.NewReader(in), &out, drv, ""); err != nil {
		t.Fatal(err)
	}
	if len(drv.prompts) != 3 || drv.prompts[1] != "steer:focus on edge cases" || drv.prompts[2] != "follow_up:commit cleanly" {
		t.Fatalf("unexpected prompts: %+v", drv.prompts)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 responses, got %d", len(lines))
	}
	var first map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &first)
	if first["success"] != true {
		t.Fatalf("expected success response: %+v", first)
	}
}
