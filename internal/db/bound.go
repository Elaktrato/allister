package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync"
)

// ErrSecondConnection is returned when code running inside InTransaction
// needs a second connection (a query on the bound database while one of its
// transactions or result sets holds the only connection): waiting for it
// would never end.
var ErrSecondConnection = errors.New("db: the bound transaction has one connection and it is in use")

// InTransaction runs fn with a *sql.DB bound to one connection of d inside
// one transaction (BEGIN IMMEDIATE): everything fn does through it is
// committed when fn returns nil and rolled back otherwise, so code written
// against a *sql.DB that opens its own transactions becomes one unit. A
// transaction begun on the bound database is a SAVEPOINT of the outer one
// (its Rollback undoes only its own work). Other connections of d see none
// of it before the commit (and wait for the write lock meanwhile, up to the
// busy timeout). The bound database has a single connection: a second
// concurrent use fails with ErrSecondConnection instead of waiting forever.
// fn must not use the bound database after it returns.
func InTransaction(ctx context.Context, d *sql.DB, fn func(tx *sql.DB) error) error {
	conn, err := d.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Raw(func(dc any) error {
		raw, ok := dc.(rawConn)
		if !ok {
			return fmt.Errorf("db: driver connection %T cannot be bound", dc)
		}
		// the end of the transaction must happen whatever ctx does
		endCtx := context.WithoutCancel(ctx)
		if _, err := raw.ExecContext(ctx, "BEGIN IMMEDIATE", nil); err != nil {
			return fmt.Errorf("db: begin: %w", err)
		}
		bc := &boundConn{raw: raw}
		bound := sql.OpenDB(bc)
		bound.SetMaxIdleConns(1)
		ferr := fn(bound)
		bound.Close()
		if ferr == nil {
			if _, err := raw.ExecContext(endCtx, "COMMIT", nil); err != nil {
				ferr = fmt.Errorf("db: commit: %w", err)
			} else {
				return nil
			}
		}
		if _, err := raw.ExecContext(endCtx, "ROLLBACK", nil); err != nil {
			return errors.Join(ferr, fmt.Errorf("db: rollback: %w", err))
		}
		return ferr
	})
}

// rawConn is what the bound connection needs from the driver's connection.
type rawConn interface {
	driver.Conn
	driver.ExecerContext
	driver.QueryerContext
	driver.ConnPrepareContext
}

// boundConn is both the connector of the bound database and its only
// connection: it forwards to the raw connection, never closes it, and maps
// transactions to savepoints.
type boundConn struct {
	raw rawConn

	mu     sync.Mutex
	handed bool // the pool holds the connection
	depth  int  // savepoints opened so far (names stay unique)
}

func (c *boundConn) Connect(context.Context) (driver.Conn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.handed {
		return nil, ErrSecondConnection
	}
	c.handed = true
	return c, nil
}

func (c *boundConn) Driver() driver.Driver { return boundDriver{} }

func (c *boundConn) Prepare(query string) (driver.Stmt, error) {
	return c.raw.PrepareContext(context.Background(), query)
}

func (c *boundConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.raw.PrepareContext(ctx, query)
}

func (c *boundConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.raw.ExecContext(ctx, query, args)
}

func (c *boundConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.raw.QueryContext(ctx, query, args)
}

// Close hands the connection back (the raw one stays open: it belongs to
// the outer pool).
func (c *boundConn) Close() error {
	c.mu.Lock()
	c.handed = false
	c.mu.Unlock()
	return nil
}

func (c *boundConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *boundConn) BeginTx(ctx context.Context, _ driver.TxOptions) (driver.Tx, error) {
	c.mu.Lock()
	c.depth++
	name := fmt.Sprintf("bound_%d", c.depth)
	c.mu.Unlock()
	if _, err := c.raw.ExecContext(ctx, "SAVEPOINT "+name, nil); err != nil {
		return nil, err
	}
	return &savepoint{c: c, name: name}, nil
}

func (c *boundConn) ResetSession(context.Context) error { return nil }

func (c *boundConn) IsValid() bool { return true }

// savepoint is a transaction of the bound database.
type savepoint struct {
	c    *boundConn
	name string
}

func (s *savepoint) Commit() error {
	_, err := s.c.raw.ExecContext(context.Background(), "RELEASE "+s.name, nil)
	return err
}

func (s *savepoint) Rollback() error {
	ctx := context.Background()
	if _, err := s.c.raw.ExecContext(ctx, "ROLLBACK TO "+s.name, nil); err != nil {
		return err
	}
	_, err := s.c.raw.ExecContext(ctx, "RELEASE "+s.name, nil)
	return err
}

// boundDriver exists for sql.DB.Driver; it opens nothing.
type boundDriver struct{}

func (boundDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("db: a bound database opens no connections")
}
