// Package postgres connects Oprelease to PostgreSQL and databases that speak
// its protocol.
//
// Queries are read-only in depth: the first keyword must be a reading one,
// the statement goes through the extended protocol (so "SELECT 1; DROP ..."
// is refused by the server), and it runs in a READ ONLY transaction that is
// always rolled back on a connection that is then closed. Still give
// Oprelease a role that can only SELECT: Check warns when it can do more.
package postgres

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/connectors"
)

const (
	connectTimeout   = 10 * time.Second
	statementTimeout = "20s"
	maxCell          = 4 << 10  // bytes shown per value
	maxResult        = 4 << 20  // bytes of values per result
	maxWire          = 64 << 20 // bytes read from the server per session
	maxTables        = 2000
)

// Connector is the PostgreSQL connector.
type Connector struct{}

// Kind implements connectors.Connector.
func (Connector) Kind() connectors.Kind {
	return connectors.Kind{ID: "postgres", Title: "PostgreSQL", Language: "sql", Fields: []connectors.Field{
		{Name: "host", Label: "Host", Required: true, Placeholder: "db.customer.example",
			Help: "As seen from the Oprelease server. When Oprelease runs in Docker, a database on the same PC is host.docker.internal."},
		{Name: "port", Label: "Port", Required: true, Default: "5432"},
		{Name: "database", Label: "Database", Required: true},
		{Name: "user", Label: "User", Required: true, Help: "Use a role that can only read."},
		{Name: "password", Label: "Password", Required: true, Secret: true},
		{Name: "tls", Label: "Encryption (TLS)", Required: true, Default: "verify-full", Options: []string{"verify-full", "require", "disable"},
			Help: "verify-full checks the server's certificate. require encrypts without checking it. disable is for a local database only."},
		{Name: "ca", Label: "CA certificate (PEM)", Multiline: true, Help: "Only for verify-full with a private certificate authority."},
	}}
}

// Validate implements connectors.Connector.
func (Connector) Validate(s connectors.Settings) error {
	for _, v := range s {
		if strings.ContainsRune(v, 0) {
			return connectors.Invalid("settings must be text")
		}
	}
	if h := s["host"]; strings.ContainsAny(h, "/\\,@ \t\r\n") || (strings.Contains(h, ":") && net.ParseIP(h) == nil) {
		return connectors.Invalid("Host must be one host name or IP address")
	}
	if p, err := strconv.ParseUint(s["port"], 10, 16); err != nil || p == 0 {
		return connectors.Invalid("Port must be a number from 1 to 65535")
	}
	if ca := s["ca"]; ca != "" {
		if s["tls"] != "verify-full" {
			return connectors.Invalid("a CA certificate is only used with verify-full")
		}
		if !x509.NewCertPool().AppendCertsFromPEM([]byte(ca)) {
			return connectors.Invalid("CA certificate is not a PEM certificate")
		}
	}
	return nil
}

type session struct {
	db     *sql.DB
	tlsKey string
}

// Open implements connectors.Connector.
func (c Connector) Open(ctx context.Context, s connectors.Settings) (connectors.Session, error) {
	if err := c.Validate(s); err != nil {
		return nil, err
	}
	port, _ := strconv.ParseUint(s["port"], 10, 16)
	// Built field by field, never from a connection string or the PG*
	// variables of the server's own environment.
	cfg := pq.Config{Host: s["host"], Port: uint16(port), Database: s["database"], User: s["user"], Password: s["password"],
		ApplicationName: "oprelease", ConnectTimeout: connectTimeout, ClientEncoding: "UTF8", Datestyle: "ISO, MDY", SSLMode: pq.SSLModeDisable}
	se := &session{}
	if s["tls"] != "disable" {
		tc := &tls.Config{ServerName: s["host"], InsecureSkipVerify: s["tls"] == "require"}
		if ca := s["ca"]; ca != "" {
			tc.RootCAs = x509.NewCertPool()
			tc.RootCAs.AppendCertsFromPEM([]byte(ca))
		}
		k := make([]byte, 16)
		if _, err := rand.Read(k); err != nil {
			return nil, err
		}
		// The driver takes a custom TLS config by name only.
		se.tlsKey = "oprelease-" + hex.EncodeToString(k)
		if err := pq.RegisterTLSConfig(se.tlsKey, tc); err != nil {
			return nil, err
		}
		cfg.SSLMode, cfg.SSLSNI, cfg.SSLMinProtocolVersion = pq.SSLMode("pqgo-"+se.tlsKey), true, pq.SSLProtocolVersionTLS12
	}
	pc, err := pq.NewConnectorConfig(cfg)
	if err != nil {
		_ = se.Close()
		return nil, err
	}
	pc.Dialer(dialer{})
	se.db = sql.OpenDB(pc)
	se.db.SetMaxOpenConns(1)
	if err := se.db.PingContext(ctx); err != nil {
		_ = se.Close()
		return nil, plain(err)
	}
	return se, nil
}

func (s *session) Close() error {
	var err error
	if s.db != nil {
		err = s.db.Close()
	}
	if s.tlsKey != "" {
		_ = pq.RegisterTLSConfig(s.tlsKey, nil)
	}
	return err
}

// plain keeps the server's message and hint and drops the driver's details.
func plain(err error) error {
	var pe *pq.Error
	if errors.As(err, &pe) {
		msg := pe.Message
		if strings.Contains(msg, "multiple commands into a prepared statement") {
			msg = "run one statement at a time"
		}
		if pe.Hint != "" {
			msg += " (" + pe.Hint + ")"
		}
		return errors.New(msg)
	}
	return errors.New(strings.TrimPrefix(err.Error(), "pq: "))
}

// read runs fn in a READ ONLY transaction that is always rolled back.
func (s *session) read(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return plain(err)
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx, "SET LOCAL statement_timeout = '"+statementTimeout+"'"); err != nil {
		return plain(err)
	}
	if err := fn(tx); err != nil {
		return plain(err)
	}
	return nil
}

// list runs a catalog query and calls scan for every row.
func (s *session) list(ctx context.Context, q string, args []any, scan func(*sql.Rows) error) error {
	return s.read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	})
}

// Check implements connectors.Session.
func (s *session) Check(ctx context.Context) (connectors.ServerInfo, error) {
	var i connectors.ServerInfo
	var super, writes bool
	err := s.read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT split_part(version(), ' on ', 1), current_user::text, current_database()::text,
  COALESCE((SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user), false),
  EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
    WHERE c.relkind IN ('r','p') AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
      AND has_table_privilege(c.oid, 'INSERT, UPDATE, DELETE, TRUNCATE'))`).Scan(&i.Version, &i.User, &i.Database, &super, &writes)
	})
	switch {
	case super:
		i.Warnings = append(i.Warnings, "This role is a superuser. Use a role that can only read.")
	case writes:
		i.Warnings = append(i.Warnings, "This role can change data. Oprelease only reads, but a role that can only read is safer.")
	}
	return i, err
}

// Schemas implements connectors.Session.
func (s *session) Schemas(ctx context.Context) ([]connectors.Schema, error) {
	var out []connectors.Schema
	err := s.list(ctx, `SELECT n.nspname::text, count(c.oid) FROM pg_catalog.pg_namespace n
  LEFT JOIN pg_catalog.pg_class c ON c.relnamespace = n.oid AND c.relkind IN ('r','p','v','m','f') AND NOT c.relispartition
  WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema' AND has_schema_privilege(n.oid, 'USAGE')
  GROUP BY 1 ORDER BY 1`, nil, func(r *sql.Rows) error {
		var x connectors.Schema
		if err := r.Scan(&x.Name, &x.Tables); err != nil {
			return err
		}
		out = append(out, x)
		return nil
	})
	return out, err
}

// Tables implements connectors.Session.
func (s *session) Tables(ctx context.Context, schema string) ([]connectors.Table, error) {
	var out []connectors.Table
	err := s.list(ctx, `SELECT c.relname::text,
  CASE c.relkind WHEN 'v' THEN 'view' WHEN 'm' THEN 'materialized view' WHEN 'f' THEN 'foreign table' ELSE 'table' END,
  CASE WHEN c.relkind = 'v' THEN -1 ELSE c.reltuples::bigint END, COALESCE(obj_description(c.oid, 'pg_class'), ''),
  has_table_privilege(c.oid, 'SELECT')
  FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
  WHERE n.nspname = $1 AND c.relkind IN ('r','p','v','m','f') AND NOT c.relispartition AND has_schema_privilege(n.oid, 'USAGE')
  ORDER BY 1 LIMIT $2`, []any{schema, maxTables}, func(r *sql.Rows) error {
		x := connectors.Table{Schema: schema}
		if err := r.Scan(&x.Name, &x.Type, &x.Rows, &x.Comment, &x.Readable); err != nil {
			return err
		}
		x.Sample = sample(schema, x.Name)
		out = append(out, x)
		return nil
	})
	return out, err
}

func sample(schema, table string) string {
	return fmt.Sprintf("SELECT * FROM %s.%s LIMIT %d", pq.QuoteIdentifier(schema), pq.QuoteIdentifier(table), connectors.DefaultRows)
}

// Columns implements connectors.Session.
func (s *session) Columns(ctx context.Context, schema, table string) ([]connectors.Column, error) {
	var out []connectors.Column
	err := s.list(ctx, `SELECT a.attname::text, format_type(a.atttypid, a.atttypmod), NOT a.attnotnull,
  EXISTS (SELECT 1 FROM pg_catalog.pg_index i WHERE i.indrelid = c.oid AND i.indisprimary AND a.attnum = ANY (i.indkey)),
  COALESCE(col_description(c.oid, a.attnum), '')
  FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_class c ON c.oid = a.attrelid JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
  WHERE n.nspname = $1 AND c.relname = $2 AND a.attnum > 0 AND NOT a.attisdropped AND has_schema_privilege(n.oid, 'USAGE')
  ORDER BY a.attnum`, []any{schema, table}, func(r *sql.Rows) error {
		var x connectors.Column
		if err := r.Scan(&x.Name, &x.Type, &x.Nullable, &x.Key, &x.Comment); err != nil {
			return err
		}
		out = append(out, x)
		return nil
	})
	if err == nil && len(out) == 0 {
		return nil, connectors.ErrNotFound
	}
	return out, err
}

// Query implements connectors.Session.
func (s *session) Query(ctx context.Context, q string, maxRows int) (connectors.Result, error) {
	res := connectors.Result{Columns: []connectors.ResultColumn{}, Rows: [][]*string{}}
	if err := readOnlyStatement(q); err != nil {
		return res, err
	}
	// Cancelling makes the server stop a query whose remaining rows are not
	// wanted; closing the rows alone would read them all.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	err := s.read(ctx, func(tx *sql.Tx) error {
		// Prepare uses the extended protocol, which takes one statement only.
		// Without it the driver would send "SELECT 1; COMMIT; DROP ..." as is.
		st, err := tx.PrepareContext(ctx, q)
		if err != nil {
			return err
		}
		rows, err := st.QueryContext(ctx)
		if err != nil {
			return err
		}
		defer rows.Close()
		types, err := rows.ColumnTypes()
		if err != nil {
			return err
		}
		for _, t := range types {
			res.Columns = append(res.Columns, connectors.ResultColumn{Name: t.Name(), Type: strings.ToLower(t.DatabaseTypeName())})
		}
		vals, ptrs, size := make([]any, len(types)), make([]any, len(types)), 0
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if len(res.Rows) >= maxRows || size > maxResult {
				res.More = true
				cancel()
				return nil
			}
			if err := rows.Scan(ptrs...); err != nil {
				return err
			}
			row := make([]*string, len(vals))
			for i, v := range vals {
				cell, cut := formatCell(types[i].DatabaseTypeName(), v)
				res.CutCells = res.CutCells || cut
				if row[i] = cell; cell != nil {
					size += len(*cell)
				}
			}
			res.Rows = append(res.Rows, row)
		}
		return rows.Err()
	})
	return res, err
}

func formatCell(typ string, v any) (*string, bool) {
	var s string
	switch x := v.(type) {
	case nil:
		return nil, false
	case []byte:
		if typ == "BYTEA" {
			n := min(len(x), maxCell/2)
			s = `\x` + hex.EncodeToString(x[:n])
			if n < len(x) {
				s += "…"
			}
			return &s, n < len(x)
		}
		s = string(x)
	case time.Time:
		layout := time.RFC3339Nano
		switch typ {
		case "DATE":
			layout = time.DateOnly
		case "TIMESTAMP":
			layout = "2006-01-02 15:04:05.999999"
		case "TIME":
			layout = "15:04:05.999999"
		case "TIMETZ":
			layout = "15:04:05.999999Z07:00"
		}
		s = x.Format(layout)
	default:
		s = fmt.Sprint(x)
	}
	if len(s) <= maxCell {
		return &s, false
	}
	cut := maxCell
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	s = s[:cut] + "…"
	return &s, true
}

// dialer limits how much one session may read, so a huge result or a hostile
// server cannot stream without end.
type dialer struct{}

func (d dialer) Dial(network, addr string) (net.Conn, error) {
	return d.DialTimeout(network, addr, connectTimeout)
}

func (d dialer) DialTimeout(network, addr string, t time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), t)
	defer cancel()
	return d.DialContext(ctx, network, addr)
}

func (dialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	// Checked on the address actually dialled (after DNS), so a name that
	// resolves to a cloud metadata service cannot be used to reach it.
	nd := net.Dialer{Control: func(_, address string, _ syscall.RawConn) error { return refuseAddr(address) }}
	c, err := nd.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return &limitConn{Conn: c, r: &io.LimitedReader{R: c, N: maxWire}}, nil
}

type limitConn struct {
	net.Conn
	r *io.LimitedReader
}

func (c *limitConn) Read(p []byte) (int, error) {
	if c.r.N <= 0 {
		return 0, errors.New("the result is too large, select fewer columns or rows")
	}
	return c.r.Read(p)
}

// refuseAddr turns away addresses no customer database lives at: link-local
// (169.254.0.0/16 holds cloud metadata services that hand out credentials),
// unspecified and multicast. Private and loopback addresses stay allowed:
// customer databases sit on private networks.
func refuseAddr(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("not an IP address: %s", host)
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() || ip.Equal(net.ParseIP("fd00:ec2::254")) {
		return fmt.Errorf("%s is a link-local, metadata or unspecified address, not a database", ip)
	}
	return nil
}
