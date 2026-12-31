package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"

	"github.com/okhiroyuki/kagi-news-ja/internal/kaginews"
)

func main() {
	refresh := flag.Bool("refresh", false, "fetch Kagi News, translate untranslated clusters, then exit")
	backfill := flag.Bool("backfill", false, "translate every untranslated cluster of translated categories, then exit")
	configPath := flag.String("config", "config.json", "path to config file")
	flag.Parse()

	cfg, err := kaginews.LoadConfig(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	db, err := kaginews.OpenDB(kaginews.ResolveDBPath(cfg))
	if err != nil {
		log.Fatalf("db: %v", err)
	}
	defer db.Close()

	if *refresh {
		kaginews.RunRefresh(cfg, db)
		return
	}

	if *backfill {
		log.Print(kaginews.RunBackfill(cfg, db))
		return
	}

	srv := kaginews.NewServer(cfg, db)
	srv.StartRefreshScheduler()
	srv.StartTranslateSweeper()
	log.Printf("listening on :%d", cfg.Port)
	if err := http.ListenAndServe(fmt.Sprintf("%s:%d", cfg.Bind, cfg.Port), srv); err != nil {
		log.Fatalf("server: %v", err)
	}
}
