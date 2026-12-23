package store

import (
	"context"
	"net/url"
	"os"
	"testing"
	"time"
)

// What visitors choose cannot keep the figures of every page waiting.
func TestReaderPools(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	address, err := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.pool.QueryRow(ctx, `select '/' || current_database()`).Scan(&address.Path); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReader(ctx, address.String())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	for range reader.pool.Config().MaxConns {
		conn, err := reader.pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
	}
	if _, err := reader.Status(ctx); err != nil {
		t.Error(err)
	}
	if _, err := reader.List(ctx, Filter{}, 1); err != nil {
		t.Error(err)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := reader.List(short, Filter{Before: "1.0x1.0"}, 1); err == nil {
		t.Error("a filter was given a connection of the pages")
	}
}
