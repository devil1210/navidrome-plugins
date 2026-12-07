package downloader

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCopyFileAtomicSMB(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.m4a")
	dst := filepath.Join(dir, "sub", "01 - Track.m4a")
	if err := os.WriteFile(src, []byte("audio-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CopyFileAtomicSMB(src, dst); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "audio-bytes" {
		t.Fatalf("unexpected file contents: %q", string(got))
	}
}
