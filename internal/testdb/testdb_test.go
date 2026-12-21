package testdb

import (
	"context"
	"testing"
)

func TestMigrationsApply(t *testing.T) {
	pool := New(t)
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM users").Scan(&n); err != nil {
		t.Fatal(err)
	}
}
