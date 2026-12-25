// Command opermit follows the chain (index), serves the site, the API and the RPC
// (serve) and sends bundles (bundle).
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/index"
	"github.com/Huginn-Tech/opermit/internal/store"
	"github.com/Huginn-Tech/opermit/internal/web"
)

func main() {
	if len(os.Args) != 2 || !slices.Contains([]string{"index", "serve", "bundle"}, os.Args[1]) {
		fmt.Fprintln(os.Stderr, "usage: opermit index | serve | bundle")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	open := store.Open
	if os.Args[1] == "serve" {
		open = store.OpenReader
	}
	db, err := open(ctx, env("DATABASE_URL", "postgres://opermit:opermit@localhost/opermit"))
	if err == nil {
		defer db.Close()
		node := eth.New(env("RPC_URL", "http://localhost:8545"))
		switch os.Args[1] {
		case "index":
			err = index.Run(ctx, node, db)
		case "serve":
			err = web.Serve(ctx, env("LISTEN", ":8080"), os.Getenv("BUNDLER_URL"), db)
		case "bundle":
			err = runBundler(ctx, node, db)
		}
	}
	if err != nil {
		slog.Error("opermit", "err", err)
		os.Exit(1)
	}
}

func runBundler(ctx context.Context, node *eth.Client, db *store.DB) error {
	key, err := bundle.LoadKey()
	if err != nil {
		return err
	}
	if err := db.Lock(ctx, "the wallet "+eth.Address(key.PubKey())); err != nil {
		return err
	}
	wallet, err := bundle.OpenWallet(ctx, node, db, key)
	if err != nil {
		return err
	}
	sponsor, err := bundle.LoadSponsor()
	if err != nil {
		return err
	}
	b := bundle.New(node, db, wallet, sponsor)
	if addr := os.Getenv("BUNDLER_DEBUG_ADDR"); addr != "" { // for the public bundler tests only
		return b.RunDebug(ctx, addr, env("BUNDLER_DEBUG_RPC", "http://127.0.0.1:8080/rpc"), db.ClearPool)
	}
	return b.Run(ctx, env("BUNDLE_ADDR", "127.0.0.1:8611"))
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
