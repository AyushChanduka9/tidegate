// Package storetest gives tests a database of their own on a real Postgres.
package storetest

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"tidegate/internal/store"
)

// Open returns an empty, unmigrated store. It skips the test when
// TIDEGATE_TEST_DSN is not set.
func Open(t *testing.T) *store.Store {
	t.Helper()
	dsn := os.Getenv("TIDEGATE_TEST_DSN")
	if dsn == "" {
		t.Skip("TIDEGATE_TEST_DSN is not set; run `make test`")
	}
	name := fmt.Sprintf("tidegate_test_%d", time.Now().UnixNano())
	exec := func(q string) {
		c, err := pgx.Connect(context.Background(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close(context.Background())
		if _, err := c.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE DATABASE " + name)
	s, err := store.Open(t.Context(), dsn[:strings.LastIndex(dsn, "/")+1]+name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(); exec("DROP DATABASE " + name + " WITH (FORCE)") })
	return s
}
