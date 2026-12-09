package larabug

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"sync"
)

// A database driver for the tests: it remembers the statements and the
// arguments it was given, and answers every query with one row.

type fakeDB struct {
	mu        sync.Mutex
	run       []string
	arguments []any
}

func (db *fakeDB) note(query string, args []driver.NamedValue) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.run = append(db.run, query)
	for _, arg := range args {
		db.arguments = append(db.arguments, arg.Value)
	}
}

// fakeDriver has the modern interfaces: QueryerContext and ExecerContext.
type fakeDriver struct{ db *fakeDB }

func (d fakeDriver) Open(string) (driver.Conn, error) { return &fakeConn{db: d.db}, nil }

type fakeConn struct{ db *fakeDB }

func (c *fakeConn) Prepare(query string) (driver.Stmt, error) {
	return &fakeStmt{db: c.db, query: query}, nil
}
func (c *fakeConn) Close() error              { return nil }
func (c *fakeConn) Begin() (driver.Tx, error) { return fakeTx{}, nil }
func (c *fakeConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.db.note(query, args)
	return &fakeRows{}, nil
}
func (c *fakeConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.db.note(query, args)
	return driver.RowsAffected(1), nil
}

// oldDriver only prepares statements, so database/sql takes that way.
type oldDriver struct{ db *fakeDB }

func (d oldDriver) Open(string) (driver.Conn, error) { return &oldConn{db: d.db}, nil }

type oldConn struct{ db *fakeDB }

func (c *oldConn) Prepare(query string) (driver.Stmt, error) {
	return &fakeStmt{db: c.db, query: query}, nil
}
func (c *oldConn) Close() error              { return nil }
func (c *oldConn) Begin() (driver.Tx, error) { return fakeTx{}, nil }

type fakeStmt struct {
	db    *fakeDB
	query string
}

func (s *fakeStmt) Close() error  { return nil }
func (s *fakeStmt) NumInput() int { return -1 }
func (s *fakeStmt) Exec(args []driver.Value) (driver.Result, error) {
	s.db.note(s.query, valuesToNamed(args))
	return driver.RowsAffected(1), nil
}
func (s *fakeStmt) Query(args []driver.Value) (driver.Rows, error) {
	s.db.note(s.query, valuesToNamed(args))
	return &fakeRows{}, nil
}

func valuesToNamed(values []driver.Value) []driver.NamedValue {
	named := make([]driver.NamedValue, len(values))
	for index, value := range values {
		named[index] = driver.NamedValue{Ordinal: index + 1, Value: value}
	}
	return named
}

type fakeTx struct{}

func (fakeTx) Commit() error   { return nil }
func (fakeTx) Rollback() error { return nil }

type fakeRows struct{ done bool }

func (r *fakeRows) Columns() []string { return []string{"id"} }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = int64(1)
	return nil
}

var registerFakeDrivers sync.Once

func fakeDrivers() {
	registerFakeDrivers.Do(func() {
		sql.Register("larabug-fake", fakeDriver{db: &fakeDB{}})
	})
}
