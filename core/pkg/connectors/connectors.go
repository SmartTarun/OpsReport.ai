// Package connectors lets an engineer look into a customer's data sources
// from Oprelease: save a connection, test it, browse its schemas and tables
// and run read-only queries.
//
// The package knows nothing about any one database. A data source plugs in
// by implementing Connector (what to ask for, how to open it) and Session
// (what can be done once open); the console renders its form from Kind, so a
// new connector needs no console change. See the postgres subpackage.
//
// Guarantees, whatever the connector:
//   - secret settings are sealed at rest and never returned by the API, put
//     in errors or written to the audit trail;
//   - a saved secret is only ever sent to the target it was saved for;
//   - every query is recorded in a hash-chained audit trail before it runs.
//
// Read-only access is the connector's duty: see Session.Query.
package connectors

import (
	"context"
	"errors"
	"fmt"
)

var (
	ErrNotFound = errors.New("not found")
	ErrInvalid  = errors.New("invalid")  // the request is wrong; nothing was sent
	ErrDatabase = errors.New("database") // the data source refused or could not be reached
	ErrBusy     = errors.New("too many queries are running, try again in a moment")
)

// textError carries a message for the user and a class for errors.Is.
type textError struct {
	class error
	msg   string
}

func (e textError) Error() string { return e.msg }
func (e textError) Unwrap() error { return e.class }

// Invalid is an ErrInvalid with a message for the user.
func Invalid(format string, a ...any) error { return textError{ErrInvalid, fmt.Sprintf(format, a...)} }

// Field describes one connection setting.
type Field struct {
	Name        string   `json:"name"`
	Label       string   `json:"label"`
	Help        string   `json:"help,omitempty"`
	Placeholder string   `json:"placeholder,omitempty"`
	Default     string   `json:"default,omitempty"`
	Options     []string `json:"options,omitempty"` // a closed choice
	Required    bool     `json:"required,omitempty"`
	Secret      bool     `json:"secret,omitempty"`    // sealed at rest, write-only
	Multiline   bool     `json:"multiline,omitempty"` // e.g. a certificate
}

// Kind describes a connector to the console.
type Kind struct {
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Language string  `json:"language"` // of queries, e.g. "sql"
	Fields   []Field `json:"fields"`
}

// Settings are connection settings by field name.
type Settings map[string]string

// Connector is one type of data source. It must be safe for concurrent use.
type Connector interface {
	Kind() Kind
	// Validate checks settings without touching the network. Required
	// fields and Options are already checked.
	Validate(Settings) error
	// Open connects and signs in. ctx bounds the whole session.
	Open(ctx context.Context, s Settings) (Session, error)
}

// Session is one open connection, used for one request and then closed.
type Session interface {
	Check(ctx context.Context) (ServerInfo, error)
	Schemas(ctx context.Context) ([]Schema, error)
	Tables(ctx context.Context, schema string) ([]Table, error)
	Columns(ctx context.Context, schema, table string) ([]Column, error)
	// Query runs one read-only query and returns at most maxRows rows. The
	// implementation must make the data source itself refuse writes; a check
	// of the query text alone is not enough.
	Query(ctx context.Context, query string, maxRows int) (Result, error)
	Close() error
}

// ServerInfo is the result of a connection test.
type ServerInfo struct {
	Version  string   `json:"version"`
	User     string   `json:"user"`
	Database string   `json:"database"`
	Warnings []string `json:"warnings,omitempty"` // e.g. the account can write
}

// Schema groups tables.
type Schema struct {
	Name   string `json:"name"`
	Tables int    `json:"tables"`
}

// Table is a table, view or collection.
type Table struct {
	Schema   string `json:"schema"`
	Name     string `json:"name"`
	Type     string `json:"type"` // table | view | ...
	Rows     int64  `json:"rows"` // estimate; -1 = unknown
	Comment  string `json:"comment,omitempty"`
	Readable bool   `json:"readable"`
	Sample   string `json:"sample"` // a query that shows the first rows
}

// Column is a column or field.
type Column struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
	Key      bool   `json:"key"` // part of the primary key
	Comment  string `json:"comment,omitempty"`
}

// ResultColumn names a column of a query result.
type ResultColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// Result is a query result as text. A nil cell is NULL.
type Result struct {
	Columns   []ResultColumn `json:"columns"`
	Rows      [][]*string    `json:"rows"`
	More      bool           `json:"more"`     // rows were left out
	CutCells  bool           `json:"cutCells"` // long values were shortened
	ElapsedMS int64          `json:"elapsedMs"`
}
