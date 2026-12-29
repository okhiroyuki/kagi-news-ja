package kaginews

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadConfigDefaults(t *testing.T) {
	path := writeConfig(t, `{"categories":[{"name":"W","file":"world.json","translate":false}]}`)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Port != 8438 {
		t.Errorf("default port = %d, want 8438", cfg.Port)
	}
	if cfg.DBPath != "kagi-news.db" {
		t.Errorf("default db_path = %q, want kagi-news.db", cfg.DBPath)
	}
	if len(cfg.Categories) != 1 || cfg.Categories[0].Name != "W" {
		t.Errorf("unexpected categories: %+v", cfg.Categories)
	}
}

func TestLoadConfigNoCategories(t *testing.T) {
	path := writeConfig(t, `{"port":9}`)
	_, err := LoadConfig(path)
	if err == nil || !strings.Contains(err.Error(), "no categories") {
		t.Errorf("want no categories error, got %v", err)
	}
}

func TestLoadConfigBadJSON(t *testing.T) {
	path := writeConfig(t, "{")
	_, err := LoadConfig(path)
	if err == nil || !strings.Contains(err.Error(), "parse") {
		t.Errorf("want parse error, got %v", err)
	}
}

func TestLoadConfigMissingFile(t *testing.T) {
	_, err := LoadConfig(filepath.Join(t.TempDir(), "absent.json"))
	if err == nil || !strings.Contains(err.Error(), "read") {
		t.Errorf("want read error, got %v", err)
	}
}
