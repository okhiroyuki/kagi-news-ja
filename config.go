package main

import (
	"encoding/json"
	"fmt"
	"os"
)

// Category is one entry of config.json.
type Category struct {
	Name      string `json:"name"`
	File      string `json:"file"`      // e.g. "world.json"
	Translate bool   `json:"translate"` // false for categories already written in Japanese
}

// Config mirrors config.json.
type Config struct {
	Port       int        `json:"port"`
	DBPath     string     `json:"db_path"`
	BasePath   string     `json:"base_path"` // e.g. "/news" when served under a path prefix
	Categories []Category `json:"categories"`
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
	if cfg.DBPath == "" {
		cfg.DBPath = "kagi-news.db"
	}
	if len(cfg.Categories) == 0 {
		return nil, fmt.Errorf("%s has no categories", path)
	}
	return &cfg, nil
}
