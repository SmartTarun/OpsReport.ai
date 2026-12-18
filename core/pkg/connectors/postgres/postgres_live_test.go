//go:build postgres

// Tests against a real server with the Acme Retail demo data:
//
//	make postgres-test
package postgres

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/connectors"
)

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func live(over connectors.Settings) connectors.Settings {
	s := connectors.Settings{"host": getenv("OPRELEASE_TEST_PGHOST", "127.0.0.1"), "port": getenv("OPRELEASE_TEST_PGPORT", "55432"), "database": "acme_retail",
		"user": "fde_reader", "password": "acme-reader-local-only", "tls": "disable"}
	for k, v := range over {
		s[k] = v
	}
	return s
}

var owner = connectors.Settings{"user": "acme_owner", "password": "acme-owner-local-only"}

func dial(t *testing.T, over connectors.Settings) connectors.Session {
	t.Helper()
	s, err := Connector{}.Open(t.Context(), live(over))
	if err != nil {
		t.Fatalf("start the test database with `make postgres-up`: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestLive_CheckWarnsAboutPowerfulRoles(t *testing.T) {
	i, err := dial(t, nil).Check(t.Context())
	if err != nil || !strings.HasPrefix(i.Version, "PostgreSQL ") || i.User != "fde_reader" || i.Database != "acme_retail" || len(i.Warnings) != 0 {
		t.Fatalf("%+v %v", i, err)
	}
	if i, err = dial(t, owner).Check(t.Context()); err != nil || len(i.Warnings) != 1 {
		t.Fatalf("%+v %v", i, err)
	}
}

func TestLive_Browse(t *testing.T) {
	s := dial(t, nil)
	sch, err := s.Schemas(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	n := map[string]int{}
	for _, x := range sch {
		n[x.Name] = x.Tables
	}
	if n["sales"] != 5 || n["inventory"] != 2 {
		t.Fatalf("%v", n)
	}
	tabs, err := s.Tables(t.Context(), "sales")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]connectors.Table{}
	for _, x := range tabs {
		by[x.Name] = x
	}
	if o := by["orders"]; o.Rows != 5000 || !o.Readable || o.Type != "table" {
		t.Errorf("%+v", o)
	}
	if by["payment_tokens"].Readable || by["monthly_revenue"].Type != "view" || by["monthly_revenue"].Rows != -1 {
		t.Errorf("%+v", by)
	}
	if r, err := s.Query(t.Context(), by["customers"].Sample, 3); err != nil || len(r.Rows) != 3 || !r.More {
		t.Errorf("sample query: %+v %v", r, err)
	}
	cols, err := s.Columns(t.Context(), "sales", "customers")
	if err != nil || len(cols) != 6 || !cols[0].Key || cols[0].Type != "bigint" || cols[4].Comment == "" || !cols[4].Nullable {
		t.Errorf("%+v %v", cols, err)
	}
	if _, err := s.Columns(t.Context(), "sales", "x' OR '1'='1"); !errors.Is(err, connectors.ErrNotFound) {
		t.Errorf("%v", err)
	}
}

func TestLive_QueryTypes(t *testing.T) {
	r, err := dial(t, nil).Query(t.Context(), `SELECT 1::int, 12.50::numeric, NULL::text, ''::text, date '2026-03-01', timestamptz '2026-03-01 09:30+00',
  '{"a": 1}'::jsonb, ARRAY['x','y'], true, '\xdead'::bytea, '7d444840-9dc0-11d1-b245-5ffdce74fad2'::uuid, 'infinity'::timestamptz`, 10)
	if err != nil || len(r.Rows) != 1 || r.More {
		t.Fatalf("%+v %v", r, err)
	}
	want := []string{"1", "12.50", "NULL", "", "2026-03-01", "2026-03-01T09:30:00Z", `{"a": 1}`, "{x,y}", "true", `\xdead`, "7d444840-9dc0-11d1-b245-5ffdce74fad2", "infinity"}
	for i, w := range want {
		got := "NULL"
		if c := r.Rows[0][i]; c != nil {
			got = *c
		}
		if got != w {
			t.Errorf("column %d (%s): %q, want %q", i, r.Columns[i].Type, got, w)
		}
	}
}

// Even a superuser connection must not be able to change anything. Each case
// gets past the keyword check, so this proves the server-side guards.
func TestLive_WritesAreRefusedByTheServer(t *testing.T) {
	count := func() string {
		r, err := dial(t, owner).Query(t.Context(), "SELECT count(*) FROM sales.orders", 1)
		if err != nil {
			t.Fatal(err)
		}
		return *r.Rows[0][0]
	}
	before := count()
	for _, q := range []string{
		"WITH d AS (DELETE FROM sales.payment_tokens RETURNING 1) SELECT * FROM d",
		"SELECT * INTO sales.copy FROM sales.orders",
		"EXPLAIN ANALYZE DELETE FROM sales.order_items",
		"SELECT nextval('sales.orders_id_seq')",
		"SELECT 1; DELETE FROM sales.order_items",
		"SELECT 1; COMMIT; DROP SCHEMA sales CASCADE",
		"SELECT set_config('transaction_read_only', 'off', false)",
		"SELECT * FROM sales.orders FOR UPDATE",
	} {
		if r, err := dial(t, owner).Query(t.Context(), q, 10); err == nil {
			t.Errorf("%q was accepted: %+v", q, r)
		}
	}
	if _, err := dial(t, owner).Query(t.Context(), "SELECT 1; SELECT 2", 1); err == nil || err.Error() != "run one statement at a time" {
		t.Errorf("two statements: %v", err)
	}
	if after := count(); after != before || after != "5000" {
		t.Fatalf("orders changed from %s to %s", before, after)
	}
}

func TestLive_StopsHugeAndSlowQueries(t *testing.T) {
	start := time.Now()
	s := dial(t, nil)
	r, err := s.Query(t.Context(), "SELECT repeat('x', 100), generate_series(1, 2000000000)", 50)
	s.Close()
	if err != nil || len(r.Rows) != 50 || !r.More || time.Since(start) > 8*time.Second {
		t.Fatalf("%d rows in %s: %v", len(r.Rows), time.Since(start), err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	s = dial(t, nil)
	if _, err := s.Query(ctx, "SELECT pg_sleep(60)", 1); err == nil {
		t.Fatal("slow query finished")
	}
	s.Close()
	// Both must be gone from the server, not just abandoned by the client.
	deadline := time.Now().Add(5 * time.Second)
	for {
		r, err := dial(t, nil).Query(t.Context(), "SELECT count(*) FROM pg_stat_activity WHERE usename = current_user AND state = 'active' AND pid <> pg_backend_pid()", 1)
		if err != nil {
			t.Fatal(err)
		}
		if *r.Rows[0][0] == "0" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s queries still running on the server", *r.Rows[0][0])
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestLive_RefusesBadSignInsAndPlainServers(t *testing.T) {
	_, err := Connector{}.Open(t.Context(), live(connectors.Settings{"password": "wrong-pw"}))
	if err == nil || strings.Contains(err.Error(), "wrong-pw") || !strings.Contains(err.Error(), "password") {
		t.Errorf("%v", err)
	}
	if _, err := (Connector{}).Open(t.Context(), live(connectors.Settings{"tls": "verify-full"})); err == nil {
		t.Error("fell back to an unencrypted connection")
	}
	if _, err := dial(t, nil).Query(t.Context(), "SELECT * FROM sales.payment_tokens", 1); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("%v", err)
	}
}
