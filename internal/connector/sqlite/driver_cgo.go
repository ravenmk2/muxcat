//go:build cgo

package sqlite

import _ "github.com/mattn/go-sqlite3"

// driverName is the database/sql driver name under CGO builds.
const driverName = "sqlite3"

const driverOptions = "_busy_timeout=5000&_foreign_keys=on"
