package auth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVault_SetGetListDeleteEncrypted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "auth.json")

	v, err := OpenVault(path, "test-secret-key")
	if err != nil {
		t.Fatalf("OpenVault: %v", err)
	}

	if err := v.Set(Credential{
		Provider: "openai",
		Type:     CredentialAPIKey,
		APIKey:   "sk-test-123456",
	}); err != nil {
		t.Fatalf("Set: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(raw), "sk-test-123456") {
		t.Fatalf("plaintext secret leaked in %s", string(raw))
	}

	// Re-open from disk with same secret
	v2, err := OpenVault(path, "test-secret-key")
	if err != nil {
		t.Fatalf("reopen vault: %v", err)
	}
	got, ok := v2.Get("openai", "default")
	if !ok || got.APIKey != "sk-test-123456" {
		t.Fatalf("Get mismatch: ok=%v got=%+v", ok, got)
	}
	if len(v2.List()) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(v2.List()))
	}

	deleted, err := v2.Delete("openai", "default")
	if err != nil || !deleted {
		t.Fatalf("Delete failed: deleted=%v err=%v", deleted, err)
	}
	if len(v2.List()) != 0 {
		t.Fatalf("expected empty vault after delete")
	}
}

func TestVault_ResolveAPIKeyPriorityAndExpiry(t *testing.T) {
	dir := t.TempDir()
	v, err := OpenVault(filepath.Join(dir, "auth.json"), "sec")
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	if err := v.Set(Credential{
		Provider:    "gemini",
		Type:        CredentialOAuth,
		AccessToken: "expired-tok",
		ExpiresAt:   &past,
	}); err != nil {
		t.Fatal(err)
	}
	if key := v.ResolveAPIKey("gemini", "TEST_LOKI_MISSING_ENV"); key != "" {
		t.Fatalf("expected empty for expired token, got %q", key)
	}

	t.Setenv("TEST_LOKI_GEMINI", "env-key-wins")
	if err := v.Set(Credential{Provider: "gemini", APIKey: "vault-key"}); err != nil {
		t.Fatal(err)
	}
	if key := v.ResolveAPIKey("gemini", "TEST_LOKI_GEMINI"); key != "env-key-wins" {
		t.Fatalf("expected env var priority, got %q", key)
	}
}
