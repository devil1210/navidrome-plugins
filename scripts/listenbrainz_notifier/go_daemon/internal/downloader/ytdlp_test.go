package downloader

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCookieManagerExcludesPersonalAndValidates(t *testing.T) {
	dir := t.TempDir()
	pad := strings.Repeat("# padding\n", 120)

	pers := filepath.Join(dir, "discovery_cookies.txt")
	if err := os.WriteFile(pers, []byte(pad+"SAPISID\tabc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	valid := filepath.Join(dir, "burner_alie.txt")
	if err := os.WriteFile(valid, []byte(pad+"__Secure-3PSID\tabc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tooSmall := filepath.Join(dir, "small.txt")
	if err := os.WriteFile(tooSmall, []byte("SAPISID\tabc\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cm := NewCookieManager("", dir)
	if got := filepath.Base(cm.Current()); got != "burner_alie.txt" {
		t.Fatalf("expected only burner_alie.txt, got %q", got)
	}
	if !IsBlockError("ERROR: Sign in to confirm you’re not a bot") {
		t.Fatalf("expected typographic apostrophe block error detection")
	}
}
