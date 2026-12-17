//go:build !cgo

package sqlite

import _ "modernc.org/sqlite"

// driverName is the database/sql driver name under pure-Go builds.
const driverName = "sqlite"

const driverOptions = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
