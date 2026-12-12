package mysql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"

	gomysql "github.com/go-sql-driver/mysql"
)

type testDialer struct {
	legacy   bool
	failure  error
	sessions []*testSession
}

func (d *testDialer) Driver() driver.Driver { return gomysql.MySQLDriver{} }

func (d *testDialer) Connect(context.Context) (driver.Conn, error) {
	s := &testSession{dialer: d}
	d.sessions = append(d.sessions, s)
	return s, nil
}

type testSession struct {
	driver.Conn
	dialer        *testDialer
	attempts      int
	ready, closed bool
}

func (s *testSession) Close() error {
	s.closed = true
	return nil
}

func (s *testSession) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if query == "SELECT 1" {
		if !s.ready {
			return nil, errors.New("query reached an uninitialized connection")
		}
		if len(s.dialer.sessions) == 1 {
			return nil, driver.ErrBadConn // force the pool to retry on a fresh session
		}
		return driver.RowsAffected(0), nil
	}
	s.attempts++
	switch query {
	case "SET SESSION transaction_read_only = 1":
		if s.dialer.legacy {
			return nil, &gomysql.MySQLError{Number: 1193}
		}
	case "SET SESSION tx_read_only = 1":
		if !s.dialer.legacy || s.attempts != 2 {
			return nil, errors.New("unexpected fallback")
		}
	default:
		return nil, errors.New("unexpected statement")
	}
	if s.dialer.failure != nil {
		return nil, s.dialer.failure
	}
	s.ready = true
	return driver.RowsAffected(0), nil
}

func TestReadonlyReappliedOnPoolRetry(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		d := &testDialer{legacy: legacy}
		db := sql.OpenDB(readonlyConnector{d})
		if _, err := db.ExecContext(t.Context(), "SELECT 1"); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if len(d.sessions) != 2 || !d.sessions[0].closed || !d.sessions[1].closed {
			t.Fatal("expected two initialized and closed sessions")
		}
	}
}

func TestReadonlyInitFailureClosesSession(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		d := &testDialer{legacy: legacy, failure: &gomysql.MySQLError{Number: 1227}}
		conn, err := (readonlyConnector{d}).Connect(t.Context())
		if conn != nil || !errors.Is(err, d.failure) || !d.sessions[0].closed {
			t.Fatal("failed session must be discarded and driver error preserved")
		}
	}
}
