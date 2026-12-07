package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDotEnvAndTargets(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	content := "# comment\nNAVIDROME_URL=http://127.0.0.1:4533\nTELEGRAM_CHAT_ID=\"133994080,-100123:42\"\nQUEUE_WEB_PORT=9787\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("NAVIDROME_URL", "http://override:4533")
	t.Cleanup(func() {
		_ = os.Unsetenv("TELEGRAM_CHAT_ID")
		_ = os.Unsetenv("QUEUE_WEB_PORT")
	})

	cfg := Load(dir, envPath)
	if cfg.NavidromeURL != "http://override:4533" {
		t.Fatalf("expected env override to win, got %q", cfg.NavidromeURL)
	}
	if cfg.QueueWebPort != 9787 {
		t.Fatalf("expected QueueWebPort=9787, got %d", cfg.QueueWebPort)
	}
	if len(cfg.TelegramTargets) != 2 {
		t.Fatalf("expected 2 targets, got %d", len(cfg.TelegramTargets))
	}
	if cfg.TelegramTargets[1].ChatID != "-100123" || cfg.TelegramTargets[1].ThreadID != "42" {
		t.Fatalf("unexpected second target: %+v", cfg.TelegramTargets[1])
	}
}
