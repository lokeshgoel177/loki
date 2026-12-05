package media

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadAttachmentAndExtractMentions(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "screen.png")
	// Minimal PNG signature header bytes
	pngData := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	if err := os.WriteFile(imgPath, pngData, 0o644); err != nil {
		t.Fatal(err)
	}

	pdfPath := filepath.Join(dir, "spec.pdf")
	if err := os.WriteFile(pdfPath, []byte("%PDF-1.4\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	textPath := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(textPath, []byte("plain text"), 0o644); err != nil {
		t.Fatal(err)
	}

	atts := ExtractMentionAttachments("Please check @screen.png and @spec.pdf and @notes.txt.", dir)
	if len(atts) != 2 {
		t.Fatalf("expected 2 multimodal attachments, got %d", len(atts))
	}
	if atts[0].MediaType != "image/png" || atts[1].MediaType != "application/pdf" {
		t.Fatalf("unexpected attachment types: %+v", atts)
	}
}
