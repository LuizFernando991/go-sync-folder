package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"sync-drive/internal/server"
)

func main() {
	addr := flag.String("addr", ":8080", "HTTP address")
	data := flag.String("data", "./syncdrive-data", "server data directory")
	token := flag.String("token", os.Getenv("SYNC_DRIVE_TOKEN"), "bearer token")
	flag.Parse()

	if *token == "" {
		log.Fatal("missing token: set -token or SYNC_DRIVE_TOKEN")
	}

	store, err := server.NewStore(*data)
	if err != nil {
		log.Fatal(err)
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           server.NewHandler(store, *token),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Printf("syncdrive server listening on %s", *addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("server failed: %v", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}
