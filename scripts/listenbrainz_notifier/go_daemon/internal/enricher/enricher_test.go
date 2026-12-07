package enricher

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnricherCacheLookup(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".lbz_cache.json")
	if err := os.WriteFile(p, []byte(`{"52nd street":{"title":"52nd Street","artist":"Billy Joel","album":"52nd Street"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := NewClient("user", "", p)
	if err != nil {
		t.Fatal(err)
	}
	meta, ok := c.LookupTitle(" 52nd Street ")
	if !ok || meta.Artist != "Billy Joel" {
		t.Fatalf("unexpected lookup result: ok=%v meta=%+v", ok, meta)
	}
}
