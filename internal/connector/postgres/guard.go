package postgres

import (
	"fmt"

	"github.com/ravenmk2/muxcat/internal/connector/sqlutil"
	"github.com/ravenmk2/muxcat/internal/output"
)

// readonlyVerbs is the whitelist of leading keywords permitted on readonly
// connections, matching query.go's queryVerbs (VALUES and TABLE are
// genuinely read-only statements). SET is deliberately absent: SET
// default_transaction_read_only = off would lift the server-side
// enforcement.
var readonlyVerbs = map[string]bool{
	"SELECT": true, "SHOW": true, "EXPLAIN": true,
	"WITH": true, "VALUES": true, "TABLE": true,
}

// guardQuery applies the connector-side readonly interception before
// dialing. It is an anti-footgun measure, not a security boundary: the
// server-side default_transaction_read_only=on runtime parameter is the
// hard constraint.
func guardQuery(conn Connection, sqlText string) error {
	if !conn.Readonly {
		return nil
	}
	if kw := sqlutil.PostgresKeyword(sqlText); !readonlyVerbs[kw] {
		return output.NewError(output.CodeReadonlyViolation,
			fmt.Sprintf("statement %q is not allowed on a readonly connection", kw),
			"use a writable connection (-c), or recreate the connection without --readonly")
	}
	return nil
}
