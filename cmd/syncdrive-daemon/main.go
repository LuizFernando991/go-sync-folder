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

	"sync-drive/internal/daemon"
)

func main() {
	configPath := flag.String("config", "", "config file path")
	defaultAddr := os.Getenv("SYNCDRIVE_ADMIN_ADDR")
	if defaultAddr == "" {
		defaultAddr = "127.0.0.1:57420"
	}
	adminAddr := flag.String("addr", defaultAddr, "admin UI listen address")
	flag.Parse()

	m, err := daemon.NewManager(*configPath, log.Printf)
	if err != nil {
		log.Fatal(err)
	}

	server := &http.Server{
		Addr:              *adminAddr,
		Handler:           daemon.NewAdminHandler(m),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Printf("admin UI listening on http://%s", *adminAddr)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("admin UI failed: %v", err)
			stop()
		}
	}()

	go func() {
		if err := m.Run(ctx); err != nil {
			log.Printf("daemon failed: %v", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdownCtx)
}
