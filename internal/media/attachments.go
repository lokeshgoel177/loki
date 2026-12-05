package media

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const MaxAttachmentBytes = 20 * 1024 * 1024 // 20MB cap

// Attachment represents a validated binary multimodal payload (image or PDF).
type Attachment struct {
	Filename   string `json:"filename,omitempty"`
	MediaType  string `json:"media_type"`
	DataBase64 string `json:"data_base64"`
	SizeBytes  int    `json:"size_bytes"`
}

// SupportedMimeTypes lists image & document MIME types accepted across vision/multimodal providers.
var SupportedMimeTypes = map[string]bool{
	"image/png":       true,
	"image/jpeg":      true,
	"image/webp":      true,
	"image/gif":       true,
	"application/pdf": true,
}

// DetectMimeType infers the MIME type from file extension first, then magic header bytes.
func DetectMimeType(path string, header []byte) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".pdf":
		return "application/pdf"
	}
	if len(header) > 0 {
		detected := http.DetectContentType(header)
		if idx := strings.Index(detected, ";"); idx > 0 {
			detected = detected[:idx]
		}
		return strings.TrimSpace(detected)
	}
	return ""
}

// LoadAttachment reads and validates an image or PDF file from disk.
func LoadAttachment(path string) (Attachment, error) {
	cleaned := strings.Trim(strings.TrimSpace(path), `"'`)
	if cleaned == "" {
		return Attachment{}, fmt.Errorf("media: empty path")
	}
	info, err := os.Stat(cleaned)
	if err != nil {
		return Attachment{}, fmt.Errorf("media: stat %q: %w", cleaned, err)
	}
	if info.Size() > MaxAttachmentBytes {
		return Attachment{}, fmt.Errorf("media: attachment %q exceeds %d bytes", cleaned, MaxAttachmentBytes)
	}

	raw, err := os.ReadFile(cleaned)
	if err != nil {
		return Attachment{}, fmt.Errorf("media: read %q: %w", cleaned, err)
	}

	mimeType := DetectMimeType(cleaned, raw)
	if !SupportedMimeTypes[mimeType] {
		return Attachment{}, fmt.Errorf("media: unsupported mime type %q for %q", mimeType, cleaned)
	}

	return Attachment{
		Filename:   filepath.Base(cleaned),
		MediaType:  mimeType,
		DataBase64: base64.StdEncoding.EncodeToString(raw),
		SizeBytes:  len(raw),
	}, nil
}

// ExtractMentionAttachments discovers @path mentions referencing existing supported
// image or PDF files and returns loaded Attachment payloads.
func ExtractMentionAttachments(prompt, workingDir string) []Attachment {
	tokens := strings.Fields(prompt)
	var out []Attachment
	seen := make(map[string]bool)

	for _, tok := range tokens {
		if !strings.HasPrefix(tok, "@") || len(tok) <= 1 {
			continue
		}
		candidate := strings.TrimRight(strings.TrimPrefix(tok, "@"), ",.;:!?)\"'")
		candidate = strings.TrimLeft(candidate, "\"'")
		if candidate == "" {
			continue
		}
		if !filepath.IsAbs(candidate) && workingDir != "" {
			candidate = filepath.Join(workingDir, candidate)
		}
		if seen[candidate] {
			continue
		}
		mime := DetectMimeType(candidate, nil)
		if !SupportedMimeTypes[mime] {
			continue
		}
		att, err := LoadAttachment(candidate)
		if err == nil {
			seen[candidate] = true
			out = append(out, att)
		}
	}
	return out
}

// ReadClipboardImage reads a PNG image from the OS clipboard using a transient subprocess
// so no GUI libraries reside on the daemon/CLI heap.
func ReadClipboardImage(ctx context.Context) (*Attachment, error) {
	tmpFile, err := os.CreateTemp("", "loki-clip-*.png")
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		psScript := fmt.Sprintf(
			`Add-Type -AssemblyName System.Windows.Forms; $img = [Windows.Forms.Clipboard]::GetImage(); if ($null -eq $img) { exit 2 }; $img.Save('%s', [System.Drawing.Imaging.ImageFormat]::Png)`,
			strings.ReplaceAll(tmpPath, "'", "''"),
		)
		cmd = exec.CommandContext(ctx, "powershell", "-NoProfile", "-Command", psScript)
	case "darwin":
		cmd = exec.CommandContext(ctx, "sh", "-c", fmt.Sprintf("pngpaste %q || osascript -e 'get the clipboard as «class PNGf»'", tmpPath))
	default:
		cmd = exec.CommandContext(ctx, "sh", "-c", fmt.Sprintf("wl-paste --type image/png > %q 2>/dev/null || xclip -selection clipboard -t image/png -o > %q", tmpPath, tmpPath))
	}

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("media: clipboard image unavailable: %w", err)
	}
	att, err := LoadAttachment(tmpPath)
	if err != nil {
		return nil, err
	}
	att.Filename = "clipboard.png"
	return &att, nil
}
