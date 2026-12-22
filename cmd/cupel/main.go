package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/Huginn-Tech/cupel/internal/bundle"
	"github.com/Huginn-Tech/cupel/internal/eth"
	"github.com/Huginn-Tech/cupel/internal/index"
	"github.com/Huginn-Tech/cupel/internal/store"
	"github.com/Huginn-Tech/cupel/internal/web"
)

func main() {
	if len(os.Args) != 2 || !slices.Contains([]string{"index", "serve", "bundle"}, os.Args[1]) {
		fmt.Fprintln(os.Stderr, "usage: cupel index | serve | bundle")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	open := store.Open
	if os.Args[1] == "serve" {
		open = store.OpenReader
	}
	db, err := open(ctx, env("DATABASE_URL", "postgres://cupel:cupel@localhost/cupel"))
	if err == nil {
		defer db.Close()
		node := eth.New(env("RPC_URL", "http://localhost:8545"))
		switch os.Args[1] {
		case "index":
			err = index.Run(ctx, node, db)
		case "serve":
			err = web.Serve(ctx, env("LISTEN", ":8080"), env("EXPLORER_URL", "https://testnet.qmsscan.io"), os.Getenv("BUNDLER_URL"), db)
		case "bundle":
			err = runBundler(ctx, node, db)
		}
	}
	if err != nil {
		slog.Error("cupel", "err", err)
		os.Exit(1)
	}
}

func runBundler(ctx context.Context, node *eth.Client, db *store.DB) error {
	key, err := bundle.LoadKey()
	if err != nil {
		return err
	}
	wallet, err := bundle.OpenWallet(ctx, node, db, key)
	if err != nil {
		return err
	}
	return bundle.New(node, db, wallet).Run(ctx, env("BUNDLE_ADDR", "127.0.0.1:8611"))
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
