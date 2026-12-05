package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// CredentialType classifies how a provider credential is stored and refreshed.
type CredentialType string

const (
	CredentialAPIKey CredentialType = "api_key"
	CredentialOAuth  CredentialType = "oauth"
	CredentialAWS    CredentialType = "aws"
	CredentialVertex CredentialType = "vertex"
)

// Credential holds provider authentication secrets and metadata.
type Credential struct {
	Provider     string            `json:"provider"`
	Profile      string            `json:"profile"`
	Type         CredentialType    `json:"type"`
	APIKey       string            `json:"api_key,omitempty"`
	AccessToken  string            `json:"access_token,omitempty"`
	RefreshToken string            `json:"refresh_token,omitempty"`
	ExpiresAt    *time.Time        `json:"expires_at,omitempty"`
	BaseURL      string            `json:"base_url,omitempty"`
	Extra        map[string]string `json:"extra,omitempty"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

// IsExpired reports whether an OAuth access token has expired (within a 30s grace skew).
func (c Credential) IsExpired(now time.Time) bool {
	if c.ExpiresAt == nil {
		return false
	}
	return now.Add(30 * time.Second).After(*c.ExpiresAt)
}

type vaultFile struct {
	Version    int                   `json:"version"`
	Ciphertext string                `json:"ciphertext,omitempty"`
	Nonce      string                `json:"nonce,omitempty"`
	Entries    map[string]Credential `json:"entries,omitempty"` // fallback unencrypted if no master secret
}

// Vault stores provider credentials in an AES-256-GCM encrypted auth.json file (mode 0600).
type Vault struct {
	mu      sync.RWMutex
	path    string
	key     []byte // 32-byte AES key
	entries map[string]Credential
}

// OpenVault loads or initializes an encrypted credential vault at path.
// If secret is empty, a deterministic per-user local key derived from host/user identity is used.
func OpenVault(path string, secret string) (*Vault, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("auth: vault path is required")
	}
	v := &Vault{
		path:    path,
		key:     deriveKey(secret),
		entries: make(map[string]Credential),
	}
	if err := v.load(); err != nil {
		return nil, err
	}
	return v, nil
}

func deriveKey(secret string) []byte {
	if strings.TrimSpace(secret) == "" {
		host, _ := os.Hostname()
		home, _ := os.UserHomeDir()
		secret = "loki-vault|" + host + "|" + home
	}
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

func credKey(provider, profile string) string {
	p := strings.ToLower(strings.TrimSpace(provider))
	prof := strings.ToLower(strings.TrimSpace(profile))
	if prof == "" {
		prof = "default"
	}
	return p + ":" + prof
}

func (v *Vault) load() error {
	data, err := os.ReadFile(v.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("auth: read vault %q: %w", v.path, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}

	var vf vaultFile
	if err := json.Unmarshal(data, &vf); err != nil {
		return fmt.Errorf("auth: parse vault JSON: %w", err)
	}

	if vf.Ciphertext != "" && vf.Nonce != "" {
		plain, err := decryptAESGCM(v.key, vf.Nonce, vf.Ciphertext)
		if err != nil {
			return fmt.Errorf("auth: decrypt vault: %w", err)
		}
		var entries map[string]Credential
		if err := json.Unmarshal(plain, &entries); err != nil {
			return fmt.Errorf("auth: decode decrypted credentials: %w", err)
		}
		v.entries = entries
		return nil
	}

	if vf.Entries != nil {
		v.entries = vf.Entries
	}
	return nil
}

func (v *Vault) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(v.path), 0o700); err != nil {
		return fmt.Errorf("auth: create vault dir: %w", err)
	}

	plain, err := json.Marshal(v.entries)
	if err != nil {
		return err
	}
	nonceB64, ctB64, err := encryptAESGCM(v.key, plain)
	if err != nil {
		return err
	}

	vf := vaultFile{
		Version:    1,
		Nonce:      nonceB64,
		Ciphertext: ctB64,
	}
	out, err := json.MarshalIndent(vf, "", "  ")
	if err != nil {
		return err
	}

	tmp := v.path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, v.path)
}

// Set stores or updates a provider credential in the vault.
func (v *Vault) Set(cred Credential) error {
	if strings.TrimSpace(cred.Provider) == "" {
		return errors.New("auth: provider name is required")
	}
	if strings.TrimSpace(cred.Profile) == "" {
		cred.Profile = "default"
	}
	if cred.Type == "" {
		cred.Type = CredentialAPIKey
	}
	cred.UpdatedAt = time.Now().UTC()

	v.mu.Lock()
	defer v.mu.Unlock()
	v.entries[credKey(cred.Provider, cred.Profile)] = cred
	return v.saveLocked()
}

// Get returns a credential by provider and profile ("default" if omitted).
func (v *Vault) Get(provider, profile string) (Credential, bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	c, ok := v.entries[credKey(provider, profile)]
	return c, ok
}

// Delete removes a credential profile from the vault.
func (v *Vault) Delete(provider, profile string) (bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	k := credKey(provider, profile)
	if _, ok := v.entries[k]; !ok {
		return false, nil
	}
	delete(v.entries, k)
	return true, v.saveLocked()
}

// List returns all stored credentials (sorted by provider/profile).
func (v *Vault) List() []Credential {
	v.mu.RLock()
	defer v.mu.RUnlock()
	out := make([]Credential, 0, len(v.entries))
	for _, c := range v.entries {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].Profile < out[j].Profile
	})
	return out
}

// ResolveAPIKey checks environment variables first, falling back to the vault's default profile.
func (v *Vault) ResolveAPIKey(provider string, envVars ...string) string {
	for _, env := range envVars {
		if val := strings.TrimSpace(os.Getenv(env)); val != "" {
			return val
		}
	}
	if v == nil {
		return ""
	}
	if cred, ok := v.Get(provider, "default"); ok {
		if cred.APIKey != "" {
			return cred.APIKey
		}
		if cred.AccessToken != "" && !cred.IsExpired(time.Now()) {
			return cred.AccessToken
		}
	}
	return ""
}

func encryptAESGCM(key, plaintext []byte) (string, string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", "", err
	}
	ct := gcm.Seal(nil, nonce, plaintext, nil)
	return base64.StdEncoding.EncodeToString(nonce), base64.StdEncoding.EncodeToString(ct), nil
}

func decryptAESGCM(key []byte, nonceB64, ctB64 string) ([]byte, error) {
	nonce, err := base64.StdEncoding.DecodeString(nonceB64)
	if err != nil {
		return nil, err
	}
	ct, err := base64.StdEncoding.DecodeString(ctB64)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, nonce, ct, nil)
}
