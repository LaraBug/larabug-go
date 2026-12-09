package larabug

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"time"
)

// Recording queries, by wrapping a database/sql driver. Each statement run
// with a request's context is recorded with its placeholders and its
// duration. Its arguments never leave the application, and a value written
// into the statement itself is replaced with ? before it is sent.

// Open opens a database like sql.Open, with its queries recorded under the
// driver's name as their connection:
//
//	db, err := larabug.Open("pgx", os.Getenv("DATABASE_URL"))
//
// Queries are recorded when they are run with a context the middleware gave
// the request: db.QueryContext(r.Context(), ...).
func Open(driverName, dataSourceName string) (*sql.DB, error) {
	db, err := sql.Open(driverName, dataSourceName)
	if err != nil {
		return nil, err
	}
	d := db.Driver()
	_ = db.Close()

	var connector driver.Connector
	if withContext, ok := d.(driver.DriverContext); ok {
		if connector, err = withContext.OpenConnector(dataSourceName); err != nil {
			return nil, err
		}
	} else {
		connector = dsnConnector{dsn: dataSourceName, driver: d}
	}

	return sql.OpenDB(WrapConnector(connector, driverName)), nil
}

// OpenDB opens a database from a connector like sql.OpenDB, with its queries
// recorded under the given connection name, such as "primary" or "pgsql".
func OpenDB(connector driver.Connector, connection string) *sql.DB {
	return sql.OpenDB(WrapConnector(connector, connection))
}

// WrapConnector records the queries of the connections a connector makes.
func WrapConnector(connector driver.Connector, connection string) driver.Connector {
	return &wrappedConnector{connector: connector, connection: connection}
}

// WrapDriver records the queries of a driver's connections, for registering
// it under a name of its own:
//
//	sql.Register("postgres-larabug", larabug.WrapDriver(&pq.Driver{}, "pgsql"))
func WrapDriver(d driver.Driver, connection string) driver.Driver {
	if withContext, ok := d.(driver.DriverContext); ok {
		return &wrappedDriverContext{wrappedDriver{driver: d, connection: connection}, withContext}
	}
	return &wrappedDriver{driver: d, connection: connection}
}

type dsnConnector struct {
	dsn    string
	driver driver.Driver
}

func (c dsnConnector) Connect(context.Context) (driver.Conn, error) { return c.driver.Open(c.dsn) }
func (c dsnConnector) Driver() driver.Driver                        { return c.driver }

type wrappedConnector struct {
	connector  driver.Connector
	connection string
}

func (c *wrappedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &wrappedConn{Conn: conn, connection: c.connection}, nil
}

func (c *wrappedConnector) Driver() driver.Driver {
	return &wrappedDriver{driver: c.connector.Driver(), connection: c.connection}
}

type wrappedDriver struct {
	driver     driver.Driver
	connection string
}

func (d *wrappedDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.driver.Open(name)
	if err != nil {
		return nil, err
	}
	return &wrappedConn{Conn: conn, connection: d.connection}, nil
}

type wrappedDriverContext struct {
	wrappedDriver
	withContext driver.DriverContext
}

func (d *wrappedDriverContext) OpenConnector(name string) (driver.Connector, error) {
	connector, err := d.withContext.OpenConnector(name)
	if err != nil {
		return nil, err
	}
	return WrapConnector(connector, d.connection), nil
}

// recordQuery notes a statement in the request its context belongs to.
func recordQuery(ctx context.Context, connection, query string, started time.Time) {
	w := workFrom(ctx)
	if w == nil {
		return
	}
	c := current.Load()
	if c == nil || c.telemetry == nil || !c.telemetry.config.Requests {
		return
	}

	duration := time.Since(started)
	w.mu.Lock()
	w.queryCount++
	if w.detail && len(w.queries) < c.telemetry.config.RequestMaxQueries {
		w.queries = append(w.queries, queryRecord{sql: query, connection: connection, started: started, duration: duration})
	}
	w.mu.Unlock()
}

// wrappedConn passes everything on to the driver's connection, and records
// the statements it runs. Where the driver lacks a method database/sql
// prefers, it answers driver.ErrSkip, so database/sql takes the way the
// driver has.
type wrappedConn struct {
	driver.Conn
	connection string
}

func (c *wrappedConn) Prepare(query string) (driver.Stmt, error) {
	stmt, err := c.Conn.Prepare(query)
	if err != nil {
		return nil, err
	}
	return &wrappedStmt{Stmt: stmt, query: query, connection: c.connection}, nil
}

func (c *wrappedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	var stmt driver.Stmt
	var err error
	if preparer, ok := c.Conn.(driver.ConnPrepareContext); ok {
		stmt, err = preparer.PrepareContext(ctx, query)
	} else {
		stmt, err = c.Conn.Prepare(query)
	}
	if err != nil {
		return nil, err
	}
	return &wrappedStmt{Stmt: stmt, query: query, connection: c.connection}, nil
}

func (c *wrappedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	started := time.Now()
	var result driver.Result
	var err error
	switch execer := c.Conn.(type) {
	case driver.ExecerContext:
		result, err = execer.ExecContext(ctx, query, args)
	case driver.Execer: //nolint:staticcheck // the drivers that only have the old interface
		values, convertErr := namedToValues(args)
		if convertErr != nil {
			return nil, driver.ErrSkip
		}
		result, err = execer.Exec(query, values)
	default:
		return nil, driver.ErrSkip
	}
	if !errors.Is(err, driver.ErrSkip) {
		recordQuery(ctx, c.connection, query, started)
	}
	return result, err
}

func (c *wrappedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	started := time.Now()
	var rows driver.Rows
	var err error
	switch queryer := c.Conn.(type) {
	case driver.QueryerContext:
		rows, err = queryer.QueryContext(ctx, query, args)
	case driver.Queryer: //nolint:staticcheck // the drivers that only have the old interface
		values, convertErr := namedToValues(args)
		if convertErr != nil {
			return nil, driver.ErrSkip
		}
		rows, err = queryer.Query(query, values)
	default:
		return nil, driver.ErrSkip
	}
	if !errors.Is(err, driver.ErrSkip) {
		recordQuery(ctx, c.connection, query, started)
	}
	return rows, err
}

func (c *wrappedConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	if beginner, ok := c.Conn.(driver.ConnBeginTx); ok {
		return beginner.BeginTx(ctx, options)
	}
	return c.Conn.Begin() //nolint:staticcheck // the drivers that only have the old method
}

func (c *wrappedConn) Ping(ctx context.Context) error {
	if pinger, ok := c.Conn.(driver.Pinger); ok {
		return pinger.Ping(ctx)
	}
	return nil
}

func (c *wrappedConn) ResetSession(ctx context.Context) error {
	if resetter, ok := c.Conn.(driver.SessionResetter); ok {
		return resetter.ResetSession(ctx)
	}
	return nil
}

func (c *wrappedConn) IsValid() bool {
	if validator, ok := c.Conn.(driver.Validator); ok {
		return validator.IsValid()
	}
	return true
}

func (c *wrappedConn) CheckNamedValue(value *driver.NamedValue) error {
	if checker, ok := c.Conn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

// Raw is the driver's own connection, for code that reaches it with
// sql.Conn.Raw and a type assertion.
func (c *wrappedConn) Raw() driver.Conn {
	return c.Conn
}

type wrappedStmt struct {
	driver.Stmt
	query      string
	connection string
}

func (s *wrappedStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	started := time.Now()
	var result driver.Result
	var err error
	if execer, ok := s.Stmt.(driver.StmtExecContext); ok {
		result, err = execer.ExecContext(ctx, args)
	} else {
		values, convertErr := namedToValues(args)
		if convertErr != nil {
			return nil, convertErr
		}
		result, err = s.Stmt.Exec(values) //nolint:staticcheck // the drivers that only have the old method
	}
	recordQuery(ctx, s.connection, s.query, started)
	return result, err
}

func (s *wrappedStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	started := time.Now()
	var rows driver.Rows
	var err error
	if queryer, ok := s.Stmt.(driver.StmtQueryContext); ok {
		rows, err = queryer.QueryContext(ctx, args)
	} else {
		values, convertErr := namedToValues(args)
		if convertErr != nil {
			return nil, convertErr
		}
		rows, err = s.Stmt.Query(values) //nolint:staticcheck // the drivers that only have the old method
	}
	recordQuery(ctx, s.connection, s.query, started)
	return rows, err
}

func (s *wrappedStmt) CheckNamedValue(value *driver.NamedValue) error {
	if checker, ok := s.Stmt.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

func (s *wrappedStmt) ColumnConverter(index int) driver.ValueConverter {
	if converter, ok := s.Stmt.(driver.ColumnConverter); ok { //nolint:staticcheck // the drivers that only have the old interface
		return converter.ColumnConverter(index)
	}
	return driver.DefaultParameterConverter
}

func namedToValues(args []driver.NamedValue) ([]driver.Value, error) {
	values := make([]driver.Value, len(args))
	for index, arg := range args {
		if arg.Name != "" {
			return nil, errors.New("larabug: the driver does not take named arguments")
		}
		values[index] = arg.Value
	}
	return values, nil
}
