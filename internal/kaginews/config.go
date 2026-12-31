package kaginews

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Category is one entry of config.json.
type Category struct {
	Name      string `json:"name"`
	File      string `json:"file"`      // e.g. "world.json"
	Translate bool   `json:"translate"` // false for categories already written in Japanese
}

// Config mirrors config.json.
type Config struct {
	Port        int        `json:"port"`
	Bind        string     `json:"bind"`         // listen address; "0.0.0.0" exposes the server to the LAN
	DBPath      string     `json:"db_path"`
	BasePath    string     `json:"base_path"`    // e.g. "/news" when served under a path prefix
	OllamaURL   string     `json:"ollama_url"`   // fallback translator: Ollama server URL
	OllamaModel string     `json:"ollama_model"` // fallback translator: model name; empty disables the fallback
	Categories  []Category `json:"categories"`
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
	if len(cfg.Categories) == 0 {
		return nil, fmt.Errorf("%s has no categories", path)
	}
	return &cfg, nil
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
