package postgres

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/connectors"
)

func TestReadOnlyStatement(t *testing.T) {
	for _, q := range []string{
		"SELECT 1", "  select 1;", "-- note\nSELECT 1", "/* a /* nested */ b */ WITH x AS (SELECT 1) SELECT * FROM x",
		"(SELECT 1) UNION (SELECT 2)", "EXPLAIN SELECT 1", "SHOW server_version", "TABLE sales.orders", "VALUES (1)",
	} {
		if err := readOnlyStatement(q); err != nil {
			t.Errorf("%q: %v", q, err)
		}
	}
	for _, q := range []string{
		"", ";", "-- only a comment", "/* open", "DELETE FROM a", "insert into a values (1)", "COPY (SELECT 1) TO PROGRAM 'id'",
		"/* x */ DROP TABLE a", "DO $$ BEGIN END $$", "SET ROLE postgres", "COMMIT", "BEGIN", "CALL p()", "selectx", "VACUUM",
	} {
		if err := readOnlyStatement(q); !errors.Is(err, connectors.ErrInvalid) {
			t.Errorf("%q accepted: %v", q, err)
		}
	}
}

func settings(over connectors.Settings) connectors.Settings {
	s := connectors.Settings{"host": "db.acme.example", "port": "5432", "database": "acme", "user": "reader", "password": "pw", "tls": "verify-full"}
	for k, v := range over {
		s[k] = v
	}
	return s
}

func TestValidate(t *testing.T) {
	c := Connector{}
	if err := c.Validate(settings(nil)); err != nil {
		t.Fatal(err)
	}
	for name, o := range map[string]connectors.Settings{
		"port text": {"port": "abc"}, "port range": {"port": "70000"}, "socket path": {"host": "/var/run/postgresql"},
		"host list": {"host": "a,b"}, "url": {"host": "postgres://a"}, "bad ca": {"ca": "not a certificate"}, "nul": {"user": "a\x00b"},
		"ca without verification": {"tls": "require", "ca": string(selfSigned(t, "x").pem)},
	} {
		if err := c.Validate(settings(o)); !errors.Is(err, connectors.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestKind_DefaultsToVerifiedTLSAndHidesPassword(t *testing.T) {
	for _, f := range (Connector{}).Kind().Fields {
		if f.Name == "tls" && f.Default != "verify-full" {
			t.Errorf("tls default %q", f.Default)
		}
		if f.Name == "password" && !f.Secret {
			t.Error("password is not a secret field")
		}
	}
}

type identity struct {
	pem  []byte
	cert tls.Certificate
}

func selfSigned(t *testing.T, host string) identity {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign}
	if ip := net.ParseIP(host); ip != nil {
		tpl.IPAddresses = []net.IP{ip}
	} else {
		tpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return identity{pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}}
}

// tlsServer answers the Postgres SSLRequest and reports whether a client got
// as far as sending its startup message (user, then password) over TLS.
func tlsServer(t *testing.T, id identity, offerTLS bool) (port string, reached func() bool) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got := make(chan bool, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.ReadFull(c, make([]byte, 8)); err != nil {
			got <- false
			return
		}
		if !offerTLS {
			_, _ = c.Write([]byte("N"))
			n, _ := c.Read(make([]byte, 64))
			got <- n > 0
			return
		}
		_, _ = c.Write([]byte("S"))
		tc := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{id.cert}})
		buf := make([]byte, 256)
		n, _ := tc.Read(buf)
		got <- bytes.Contains(buf[:n], []byte("reader"))
	}()
	_, p, _ := net.SplitHostPort(ln.Addr().String())
	return p, func() bool { return <-got }
}

func TestOpen_TLS(t *testing.T) {
	good, other := selfSigned(t, "127.0.0.1"), selfSigned(t, "db.other.example")
	for _, tc := range []struct {
		name    string
		id      identity
		offer   bool
		tls, ca string
		want    bool
	}{
		{"pinned CA and matching host", good, true, "verify-full", string(good.pem), true},
		{"unknown CA", good, true, "verify-full", "", false},
		{"host mismatch", other, true, "verify-full", string(other.pem), false},
		{"require encrypts without verifying", other, true, "require", "", true},
		{"server without TLS is refused", good, false, "verify-full", string(good.pem), false},
		{"server without TLS is refused by require", good, false, "require", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port, reached := tlsServer(t, tc.id, tc.offer)
			_, err := Connector{}.Open(context.Background(), settings(connectors.Settings{"host": "127.0.0.1", "port": port, "tls": tc.tls, "ca": tc.ca}))
			if err == nil {
				t.Fatal("the fake server never completes a login")
			}
			if got := reached(); got != tc.want {
				t.Fatalf("credentials sent = %v, want %v (%v)", got, tc.want, err)
			}
		})
	}
}

func TestFormatCell(t *testing.T) {
	at := time.Date(2026, 3, 1, 9, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		typ  string
		in   any
		want string
	}{
		{"INT8", int64(42), "42"}, {"NUMERIC", []byte("12.50"), "12.50"}, {"BOOL", true, "true"}, {"DATE", at, "2026-03-01"},
		{"TIMESTAMP", at, "2026-03-01 09:30:00"}, {"TIMESTAMPTZ", at, "2026-03-01T09:30:00Z"}, {"BYTEA", []byte{0xde, 0xad}, `\xdead`}, {"FLOAT8", 0.1, "0.1"},
	} {
		if got, _ := formatCell(tc.typ, tc.in); got == nil || *got != tc.want {
			t.Errorf("%s: %v", tc.typ, got)
		}
	}
	if got, _ := formatCell("TEXT", nil); got != nil {
		t.Error("NULL must stay distinguishable from empty text")
	}
	got, cut := formatCell("TEXT", strings.Repeat("é", maxCell))
	if !cut || len(*got) > maxCell+8 || !strings.HasSuffix(*got, "é…") {
		t.Errorf("long cell: cut=%v len=%d", cut, len(*got))
	}
}

func TestQuote(t *testing.T) {
	if q := sample("sales", `we"ird`); q != `SELECT * FROM "sales"."we""ird" LIMIT 100` {
		t.Fatal(q)
	}
}
