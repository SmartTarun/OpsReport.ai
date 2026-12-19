package postgres

import (
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/connectors"
)

// readOnlyStatement accepts statements that only read. It is the first of
// two guards and exists for what a READ ONLY transaction does not stop, such
// as COPY ... TO PROGRAM. Writes hidden further inside a statement (WITH x
// AS (DELETE ...), functions) are refused by the server.
func readOnlyStatement(q string) error {
	q, ok := skipComments(q)
	if !ok {
		return connectors.Invalid("the query has a comment that is not closed")
	}
	end := strings.IndexFunc(q, func(r rune) bool { return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r != '_' })
	if end < 0 {
		end = len(q)
	}
	switch word := strings.ToUpper(q[:end]); word {
	case "SELECT", "WITH", "VALUES", "TABLE", "SHOW", "EXPLAIN":
		return nil
	case "":
		return connectors.Invalid("the query must start with SELECT, WITH, VALUES, TABLE, SHOW or EXPLAIN")
	default:
		return connectors.Invalid("connections are read-only: %.20s is not allowed. Start with SELECT, WITH, VALUES, TABLE, SHOW or EXPLAIN", word)
	}
}

// skipComments drops leading blanks, opening parentheses and comments
// (Postgres block comments nest).
func skipComments(q string) (string, bool) {
	for {
		q = strings.TrimLeft(q, " \t\r\n\f\v(")
		switch {
		case strings.HasPrefix(q, "--"):
			i := strings.IndexAny(q, "\r\n")
			if i < 0 {
				return "", true
			}
			q = q[i:]
		case strings.HasPrefix(q, "/*"):
			depth, i := 1, 2
			for depth > 0 {
				if i+1 >= len(q) {
					return "", false
				}
				switch q[i : i+2] {
				case "/*":
					depth++
					i += 2
				case "*/":
					depth--
					i += 2
				default:
					i++
				}
			}
			q = q[i:]
		default:
			return q, true
		}
	}
}
