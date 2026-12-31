package kaginews

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Category is one entry of config.json.
type Category struct {
	Name      string `json:"name"`
	File      string `json:"file"`      // e.g. "world.json"
	Translate bool   `json:"translate"` // false for categories already written in Japanese
	// Source はバッチの出所。"shasetsu" は shasetsu.jp（社説読み比べサイト）
	// から自前で取得することを意味する。空は Kagi News の公開 JSON
	Source string `json:"source,omitempty"`
}

// Config mirrors config.json.
type Config struct {
	Port        int    `json:"port"`
	Bind        string `json:"bind"` // listen address; "0.0.0.0" exposes the server to the LAN
	DBPath      string `json:"db_path"`
	BasePath    string `json:"base_path"`    // e.g. "/news" when served under a path prefix
	OllamaURL   string `json:"ollama_url"`   // fallback translator: Ollama server URL
	OllamaModel string `json:"ollama_model"` // fallback translator: model name; empty disables the fallback
	// RefreshTimes は日次更新の実行時刻（HH:MM、ローカル時刻）。Kagi News の
	// 更新は正午 UTC 頃なので既定は 00:30 のまま。shasetsu.jp は日中に
	// 逐次更新されるため、そのソースがあるなら 18:30 などを足す
	RefreshTimes []string   `json:"refresh_times"`
	Categories   []Category `json:"categories"`
}

// LoadConfig reads and validates the config file.
func LoadConfig(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if cfg.Port == 0 {
		cfg.Port = 8438
	}
	if cfg.Bind == "" {
		cfg.Bind = "127.0.0.1"
	}
	if cfg.DBPath == "" {
		cfg.DBPath = "kagi-news.db"
	}
	if cfg.OllamaURL == "" {
		cfg.OllamaURL = "http://127.0.0.1:11434"
	}
	if len(cfg.RefreshTimes) == 0 {
		cfg.RefreshTimes = []string{"00:30"}
	}
	for _, t := range cfg.RefreshTimes {
		if !isHHMM(t) {
			return nil, fmt.Errorf("%s: bad refresh_time %q (want HH:MM)", path, t)
		}
	}
	if len(cfg.Categories) == 0 {
		return nil, fmt.Errorf("%s has no categories", path)
	}
	return &cfg, nil
}

// isHHMM reports whether s is a "15:04" style clock time.
func isHHMM(s string) bool {
	h, m, ok := strings.Cut(s, ":")
	if !ok || len(h) == 0 || len(h) > 2 || len(m) != 2 {
		return false
	}
	hour, err1 := strconv.Atoi(h)
	minute, err2 := strconv.Atoi(m)
	return err1 == nil && err2 == nil && hour >= 0 && hour < 24 && minute >= 0 && minute < 60
}

// ResolveDBPath resolves a relative database path against the executable
// directory so that launchd's working directory does not matter.
func ResolveDBPath(cfg *Config) string {
	if filepath.IsAbs(cfg.DBPath) {
		return cfg.DBPath
	}
	exe, err := os.Executable()
	if err != nil {
		return cfg.DBPath
	}
	return filepath.Join(filepath.Dir(exe), cfg.DBPath)
}
