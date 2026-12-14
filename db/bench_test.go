package db_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/grey0ne/go_utils/db"
	"github.com/grey0ne/go_utils/dbtest"
)

// The cost of the tracer and the name: the same query on a pool without a tracer and on db.Open's.
func BenchmarkQuery(b *testing.B) {
	ctx := context.Background()
	url := dbtest.URL(b)
	plain, err := pgxpool.New(ctx, url)
	if err != nil {
		b.Fatal(err)
	}
	defer plain.Close()
	traced, err := db.Open(ctx, url, db.Options{})
	if err != nil {
		b.Fatal(err)
	}
	defer traced.Close()
	var n int
	b.Run("plain", func(b *testing.B) {
		for b.Loop() {
			if err := plain.QueryRow(ctx, `SELECT $1::int`, 1).Scan(&n); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("named", func(b *testing.B) {
		for b.Loop() {
			if err := db.QueryRow(ctx, traced, "bench.select", `SELECT $1::int`, 1).Scan(&n); err != nil {
				b.Fatal(err)
			}
		}
	})
}
