package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
)

func main() {
	refresh := flag.Bool("refresh", false, "fetch Kagi News, translate untranslated clusters, then exit")
	configPath := flag.String("config", "config.json", "path to config file")
	flag.Parse()

	cfg, err := LoadConfig(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	db, err := OpenDB(resolveDBPath(cfg))
	if err != nil {
		log.Fatalf("db: %v", err)
	}
	defer db.Close()

	if *refresh {
		runRefresh(cfg, db)
		return
	}

	srv := newServer(cfg, db)
	srv.startRefreshScheduler()
	log.Printf("listening on :%d", cfg.Port)
	if err := http.ListenAndServe(fmt.Sprintf("127.0.0.1:%d", cfg.Port), srv); err != nil {
		log.Fatalf("server: %v", err)
	}
}

// resolveDBPath resolves a relative database path against the executable
// directory so that launchd's working directory does not matter.
func resolveDBPath(cfg *Config) string {
	if filepath.IsAbs(cfg.DBPath) {
		return cfg.DBPath
	}
	exe, err := os.Executable()
	if err != nil {
		return cfg.DBPath
	}
	return filepath.Join(filepath.Dir(exe), cfg.DBPath)
}
