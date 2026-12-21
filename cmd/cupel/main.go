package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/Huginn-Tech/cupel/internal/eth"
	"github.com/Huginn-Tech/cupel/internal/index"
	"github.com/Huginn-Tech/cupel/internal/store"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "index" {
		fmt.Fprintln(os.Stderr, "usage: cupel index")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(ctx, env("DATABASE_URL", "postgres://cupel:cupel@localhost/cupel"))
	if err == nil {
		defer db.Close()
		err = index.Run(ctx, eth.New(env("RPC_URL", "http://localhost:8545")), db)
	}
	if err != nil {
		slog.Error("cupel", "err", err)
		os.Exit(1)
	}
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
