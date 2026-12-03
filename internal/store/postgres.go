package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

const (
	pgMaxOpenConns     = 25
	pgMaxIdleConns     = 10
	pgReadMaxOpenConns = 50
	pgReadMaxIdleConns = 15
	pgConnMaxLifetime  = 30 * time.Minute
)

var pgSQLResultFormats = pgx.QueryResultFormatsByOID{
	pgtype.BoolOID:        1,
	pgtype.ByteaOID:       1,
	pgtype.CIDOID:         1,
	pgtype.DateOID:        1,
	pgtype.Float4OID:      1,
	pgtype.Float8OID:      1,
	pgtype.Int2OID:        1,
	pgtype.Int4OID:        1,
	pgtype.Int8OID:        1,
	pgtype.OIDOID:         1,
	pgtype.TimestampOID:   1,
	pgtype.TimestamptzOID: 1,
	pgtype.XIDOID:         1,
}

// openPostgres initializes a PostgreSQL-backed Store using github.com/jackc/pgx/v5 with
// automatic '?' -> '$N' placeholder rebinding, optional read-replica pool routing, migrations, and tsvector check.
func openPostgres(ctx context.Context, dsn string, opts Options) (*Store, error) {
	return openPostgresWithDriver(ctx, &pgxDriver{}, dsn, opts)
}

func openPostgresWithDriver(ctx context.Context, drv driver.Driver, dsn string, opts Options) (*Store, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("postgres dsn is required")
	}

	s := &Store{
		dbPath:  dsn,
		dialect: DialectPostgres,
		noLock:  true,
	}

	writerPool, err := openPostgresPool(ctx, drv, dsn, &s.queryCount, pgMaxOpenConns, pgMaxIdleConns)
	if err != nil {
		return nil, err
	}
	s.writer = writerPool
	s.reader = writerPool

	if readDSN := strings.TrimSpace(opts.ReadDBURL); readDSN != "" {
		readerPool, rerr := openPostgresPool(ctx, drv, readDSN, &s.queryCount, pgReadMaxOpenConns, pgReadMaxIdleConns)
		if rerr != nil {
			_ = s.Close()
			return nil, fmt.Errorf("failed to open postgres read replica: %w", rerr)
		}
		s.reader = readerPool
	}

	if !opts.NoMigrate {
		if err := s.Migrate(ctx); err != nil {
			_ = s.Close()
			return nil, err
		}
	}

	if err := s.VerifyFTS5(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}

	return s, nil
}

// authzDB returns the writer pool on PostgreSQL so strongly consistent authz, ACL,
// session, quota, and lease reads never hit a lagged read replica, while returning the
// local WAL reader pool on SQLite to avoid MaxOpenConns(1) writer deadlocks inside WithTx.
func (s *Store) authzDB() *sql.DB {
	if s.isPostgres() || s.reader == nil {
		return s.writer
	}
	return s.reader
}

func openPostgresPool(ctx context.Context, drv driver.Driver, dsn string, counter *atomic.Int64, maxOpen, maxIdle int) (*sql.DB, error) {
	connector, err := newRebindConnector(drv, dsn, counter)
	if err != nil {
		return nil, fmt.Errorf("failed to create postgres connector: %w", err)
	}
	pool := sql.OpenDB(connector)
	pool.SetMaxOpenConns(maxOpen)
	pool.SetMaxIdleConns(maxIdle)
	pool.SetConnMaxLifetime(pgConnMaxLifetime)
	if err := pool.PingContext(ctx); err != nil {
		_ = pool.Close()
		return nil, fmt.Errorf("failed to ping postgres: %w", err)
	}
	return pool, nil
}

// pgxDriver implements database/sql/driver directly over github.com/jackc/pgx/v5
// so pgx/v5/pgxpool (and puddle/v2) is not pulled into the build graph.
type pgxDriver struct{}

func (d *pgxDriver) Open(name string) (driver.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := d.OpenConnector(name)
	if err != nil {
		return nil, err
	}
	return c.Connect(ctx)
}

func (d *pgxDriver) OpenConnector(name string) (driver.Connector, error) {
	cfg, err := pgx.ParseConfig(name)
	if err != nil {
		return nil, err
	}
	return &pgxConnector{drv: d, cfg: cfg}, nil
}

type pgxConnector struct {
	drv *pgxDriver
	cfg *pgx.ConnConfig
}

func (c *pgxConnector) Connect(ctx context.Context) (driver.Conn, error) {
	cfgCopy := c.cfg.Copy()
	conn, err := pgx.ConnectConfig(ctx, cfgCopy)
	if err != nil {
		return nil, err
	}
	return &pgxConn{
		conn:        conn,
		psRefCounts: make(map[*pgconn.StatementDescription]int),
	}, nil
}

func (c *pgxConnector) Driver() driver.Driver { return c.drv }

type pgxConn struct {
	conn        *pgx.Conn
	psRefCounts map[*pgconn.StatementDescription]int
}

func (c *pgxConn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *pgxConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if c.conn.IsClosed() {
		return nil, driver.ErrBadConn
	}
	sd, err := c.conn.Prepare(ctx, query, query)
	if err != nil {
		return nil, err
	}
	c.psRefCounts[sd]++
	return &pgxStmt{conn: c, sd: sd}, nil
}

func (c *pgxConn) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.conn.Close(ctx)
}

func (c *pgxConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *pgxConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if c.conn.IsClosed() {
		return nil, driver.ErrBadConn
	}
	var pgxOpts pgx.TxOptions
	switch sql.IsolationLevel(opts.Isolation) {
	case sql.LevelDefault:
	case sql.LevelReadUncommitted:
		pgxOpts.IsoLevel = pgx.ReadUncommitted
	case sql.LevelReadCommitted:
		pgxOpts.IsoLevel = pgx.ReadCommitted
	case sql.LevelRepeatableRead, sql.LevelSnapshot:
		pgxOpts.IsoLevel = pgx.RepeatableRead
	case sql.LevelSerializable:
		pgxOpts.IsoLevel = pgx.Serializable
	default:
		return nil, fmt.Errorf("unsupported isolation level: %v", opts.Isolation)
	}
	if opts.ReadOnly {
		pgxOpts.AccessMode = pgx.ReadOnly
	}
	tx, err := c.conn.BeginTx(ctx, pgxOpts)
	if err != nil {
		return nil, err
	}
	return &pgxTx{ctx: ctx, tx: tx}, nil
}

func (c *pgxConn) ExecContext(ctx context.Context, query string, argsV []driver.NamedValue) (driver.Result, error) {
	if c.conn.IsClosed() {
		return nil, driver.ErrBadConn
	}
	args := namedValuesToAny(argsV)
	tag, err := c.conn.Exec(ctx, query, args...)
	if err != nil {
		if pgconn.SafeToRetry(err) {
			return nil, driver.ErrBadConn
		}
		return nil, err
	}
	return driver.RowsAffected(tag.RowsAffected()), nil
}

func (c *pgxConn) QueryContext(ctx context.Context, query string, argsV []driver.NamedValue) (driver.Rows, error) {
	if c.conn.IsClosed() {
		return nil, driver.ErrBadConn
	}
	args := make([]any, 1+len(argsV))
	args[0] = pgSQLResultFormats
	for i, nv := range argsV {
		args[i+1] = nv.Value
	}
	rows, err := c.conn.Query(ctx, query, args...)
	if err != nil {
		if pgconn.SafeToRetry(err) {
			return nil, driver.ErrBadConn
		}
		return nil, err
	}
	more := rows.Next()
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	return &pgxRows{conn: c, rows: rows, skipNext: true, skipNextMore: more}, nil
}

func (c *pgxConn) Ping(ctx context.Context) error {
	if c.conn.IsClosed() {
		return driver.ErrBadConn
	}
	if err := c.conn.Ping(ctx); err != nil {
		_ = c.Close()
		return driver.ErrBadConn
	}
	return nil
}

func (c *pgxConn) ResetSession(ctx context.Context) error {
	if c.conn.IsClosed() {
		return driver.ErrBadConn
	}
	if c.conn.PgConn().TxStatus() != 'I' {
		return driver.ErrBadConn
	}
	return nil
}

func (c *pgxConn) CheckNamedValue(*driver.NamedValue) error {
	return nil
}

type pgxTx struct {
	ctx context.Context
	tx  pgx.Tx
}

func (t *pgxTx) Commit() error   { return t.tx.Commit(t.ctx) }
func (t *pgxTx) Rollback() error { return t.tx.Rollback(t.ctx) }

type pgxStmt struct {
	conn *pgxConn
	sd   *pgconn.StatementDescription
}

func (s *pgxStmt) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if rc := s.conn.psRefCounts[s.sd]; rc <= 1 {
		delete(s.conn.psRefCounts, s.sd)
		return s.conn.conn.Deallocate(ctx, s.sd.SQL)
	}
	s.conn.psRefCounts[s.sd]--
	return nil
}

func (s *pgxStmt) NumInput() int { return len(s.sd.ParamOIDs) }

func (s *pgxStmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("Stmt.Exec deprecated and not implemented")
}

func (s *pgxStmt) Query([]driver.Value) (driver.Rows, error) {
	return nil, errors.New("Stmt.Query deprecated and not implemented")
}

func (s *pgxStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	return s.conn.ExecContext(ctx, s.sd.SQL, args)
}

func (s *pgxStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return s.conn.QueryContext(ctx, s.sd.SQL, args)
}

type pgxRows struct {
	conn         *pgxConn
	rows         pgx.Rows
	valueFuncs   []func([]byte) (driver.Value, error)
	columnNames  []string
	skipNext     bool
	skipNextMore bool
}

func (r *pgxRows) Columns() []string {
	if r.columnNames == nil {
		fds := r.rows.FieldDescriptions()
		r.columnNames = make([]string, len(fds))
		for i, fd := range fds {
			r.columnNames[i] = fd.Name
		}
	}
	return r.columnNames
}

func (r *pgxRows) Close() error {
	r.rows.Close()
	return r.rows.Err()
}

func (r *pgxRows) initValueFuncs() {
	if r.valueFuncs != nil {
		return
	}
	m := r.conn.conn.TypeMap()
	fds := r.rows.FieldDescriptions()
	r.valueFuncs = make([]func([]byte) (driver.Value, error), len(fds))
	for i, fd := range fds {
		oid := fd.DataTypeOID
		format := fd.Format
		switch oid {
		case pgtype.BoolOID:
			var d bool
			sp := m.PlanScan(oid, format, &d)
			r.valueFuncs[i] = func(src []byte) (driver.Value, error) {
				err := sp.Scan(src, &d)
				return d, err
			}
		case pgtype.ByteaOID, pgtype.JSONOID, pgtype.JSONBOID, pgtype.XMLOID:
			var d []byte
			sp := m.PlanScan(oid, format, &d)
			r.valueFuncs[i] = func(src []byte) (driver.Value, error) {
				err := sp.Scan(src, &d)
				if err != nil {
					return nil, err
				}
				cp := make([]byte, len(d))
				copy(cp, d)
				return cp, nil
			}
		case pgtype.Float4OID:
			var d float32
			sp := m.PlanScan(oid, format, &d)
			r.valueFuncs[i] = func(src []byte) (driver.Value, error) {
				err := sp.Scan(src, &d)
				return float64(d), err
			}
		case pgtype.Float8OID:
			var d float64
			sp := m.PlanScan(oid, format, &d)
			r.valueFuncs[i] = func(src []byte) (driver.Value, error) {
				err := sp.Scan(src, &d)
				return d, err
			}
		case pgtype.Int2OID:
			var d int16
			sp := m.PlanScan(oid, format, &d)
			r.valueFuncs[i] = func(src []byte) (driver.Value, error) {
				err := sp.Scan(src, &d)
				return int64(d), err
			}
		case pgtype.Int4OID:
			var d int32
			sp := m.PlanScan(oid, format, &d)
			r.valueFuncs[i] = func(src []byte) (driver.Value, error) {
				err := sp.Scan(src, &d)
				return int64(d), err
			}
		case pgtype.Int8OID:
			var d int64
			sp := m.PlanScan(oid, format, &d)
			r.valueFuncs[i] = func(src []byte) (driver.Value, error) {
				err := sp.Scan(src, &d)
				return d, err
			}
		case pgtype.DateOID:
			var d pgtype.Date
			sp := m.PlanScan(oid, format, &d)
			r.valueFuncs[i] = func(src []byte) (driver.Value, error) {
				if err := sp.Scan(src, &d); err != nil {
					return nil, err
				}
				return d.Value()
			}
		case pgtype.TimestampOID:
			var d pgtype.Timestamp
			sp := m.PlanScan(oid, format, &d)
			r.valueFuncs[i] = func(src []byte) (driver.Value, error) {
				if err := sp.Scan(src, &d); err != nil {
					return nil, err
				}
				return d.Value()
			}
		case pgtype.TimestamptzOID:
			var d pgtype.Timestamptz
			sp := m.PlanScan(oid, format, &d)
			r.valueFuncs[i] = func(src []byte) (driver.Value, error) {
				if err := sp.Scan(src, &d); err != nil {
					return nil, err
				}
				return d.Value()
			}
		case pgtype.CIDOID, pgtype.OIDOID, pgtype.XIDOID:
			var d pgtype.Uint32
			sp := m.PlanScan(oid, format, &d)
			r.valueFuncs[i] = func(src []byte) (driver.Value, error) {
				if err := sp.Scan(src, &d); err != nil {
					return nil, err
				}
				return d.Value()
			}
		default:
			var d string
			sp := m.PlanScan(oid, format, &d)
			r.valueFuncs[i] = func(src []byte) (driver.Value, error) {
				err := sp.Scan(src, &d)
				return d, err
			}
		}
	}
}

func (r *pgxRows) Next(dest []driver.Value) error {
	r.initValueFuncs()

	var more bool
	if r.skipNext {
		more = r.skipNextMore
		r.skipNext = false
	} else {
		more = r.rows.Next()
	}
	if !more {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return io.EOF
	}
	for i, rv := range r.rows.RawValues() {
		if rv == nil {
			dest[i] = nil
			continue
		}
		v, err := r.valueFuncs[i](rv)
		if err != nil {
			return fmt.Errorf("convert column %d: %w", i, err)
		}
		dest[i] = v
	}
	return nil
}

func namedValuesToAny(argsV []driver.NamedValue) []any {
	args := make([]any, len(argsV))
	for i, nv := range argsV {
		args[i] = nv.Value
	}
	return args
}

type rebindConnector struct {
	drv     driver.Driver
	base    driver.Connector
	dsn     string
	counter *atomic.Int64
}

func newRebindConnector(drv driver.Driver, dsn string, counter *atomic.Int64) (*rebindConnector, error) {
	if drv == nil {
		return nil, errors.New("driver is required")
	}
	rc := &rebindConnector{
		drv:     drv,
		dsn:     dsn,
		counter: counter,
	}
	if dc, ok := drv.(driver.DriverContext); ok {
		base, err := dc.OpenConnector(dsn)
		if err != nil {
			return nil, err
		}
		rc.base = base
	}
	return rc, nil
}

func (c *rebindConnector) Connect(ctx context.Context) (driver.Conn, error) {
	var raw driver.Conn
	var err error
	if c.base != nil {
		raw, err = c.base.Connect(ctx)
	} else {
		raw, err = c.drv.Open(c.dsn)
	}
	if err != nil {
		return nil, err
	}
	return &rebindConn{Conn: raw, counter: c.counter}, nil
}

func (c *rebindConnector) Driver() driver.Driver { return c.drv }

type rebindConn struct {
	driver.Conn
	counter *atomic.Int64
}

func (c *rebindConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rebound := Rebind(DialectPostgres, query)
	if qc, ok := c.Conn.(driver.QueryerContext); ok {
		if c.counter != nil {
			c.counter.Add(1)
		}
		return qc.QueryContext(ctx, rebound, args)
	}
	//lint:ignore SA1019 fallback for drivers implementing legacy driver.Queryer
	if q, ok := c.Conn.(driver.Queryer); ok {
		if c.counter != nil {
			c.counter.Add(1)
		}
		return q.Query(rebound, namedValuesToValues(args))
	}
	st, err := c.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	var rows driver.Rows
	if sqc, ok := st.(driver.StmtQueryContext); ok {
		rows, err = sqc.QueryContext(ctx, args)
	} else {
		//lint:ignore SA1019 fallback for legacy driver.Stmt
		rows, err = st.Query(namedValuesToValues(args))
	}
	if err != nil {
		_ = st.Close()
		return nil, err
	}
	return &closeStmtRows{Rows: rows, stmt: st}, nil
}

func (c *rebindConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	rebound := Rebind(DialectPostgres, query)
	if ec, ok := c.Conn.(driver.ExecerContext); ok {
		if c.counter != nil {
			c.counter.Add(1)
		}
		return ec.ExecContext(ctx, rebound, args)
	}
	//lint:ignore SA1019 fallback for drivers implementing legacy driver.Execer
	if e, ok := c.Conn.(driver.Execer); ok {
		if c.counter != nil {
			c.counter.Add(1)
		}
		return e.Exec(rebound, namedValuesToValues(args))
	}
	st, err := c.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	if sec, ok := st.(driver.StmtExecContext); ok {
		return sec.ExecContext(ctx, args)
	}
	//lint:ignore SA1019 fallback for legacy driver.Stmt
	return st.Exec(namedValuesToValues(args))
}

func (c *rebindConn) Prepare(query string) (driver.Stmt, error) {
	st, err := c.Conn.Prepare(Rebind(DialectPostgres, query))
	if err != nil {
		return nil, err
	}
	return &rebindStmt{Stmt: st, counter: c.counter}, nil
}

func (c *rebindConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	rebound := Rebind(DialectPostgres, query)
	var st driver.Stmt
	var err error
	if pc, ok := c.Conn.(driver.ConnPrepareContext); ok {
		st, err = pc.PrepareContext(ctx, rebound)
	} else {
		st, err = c.Conn.Prepare(rebound)
	}
	if err != nil {
		return nil, err
	}
	return &rebindStmt{Stmt: st, counter: c.counter}, nil
}

func (c *rebindConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if bt, ok := c.Conn.(driver.ConnBeginTx); ok {
		return bt.BeginTx(ctx, opts)
	}
	//lint:ignore SA1019 rebindConn must satisfy driver.ConnBeginTx for drivers without it
	return c.Conn.Begin()
}

func (c *rebindConn) Ping(ctx context.Context) error {
	if p, ok := c.Conn.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *rebindConn) ResetSession(ctx context.Context) error {
	if r, ok := c.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *rebindConn) IsValid() bool {
	if v, ok := c.Conn.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

func (c *rebindConn) CheckNamedValue(nv *driver.NamedValue) error {
	if cnv, ok := c.Conn.(driver.NamedValueChecker); ok {
		return cnv.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

type rebindStmt struct {
	driver.Stmt
	counter *atomic.Int64
}

func (s *rebindStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	if qc, ok := s.Stmt.(driver.StmtQueryContext); ok {
		if s.counter != nil {
			s.counter.Add(1)
		}
		return qc.QueryContext(ctx, args)
	}
	return s.Query(namedValuesToValues(args))
}

func (s *rebindStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	if ec, ok := s.Stmt.(driver.StmtExecContext); ok {
		if s.counter != nil {
			s.counter.Add(1)
		}
		return ec.ExecContext(ctx, args)
	}
	return s.Exec(namedValuesToValues(args))
}

func namedValuesToValues(args []driver.NamedValue) []driver.Value {
	vals := make([]driver.Value, len(args))
	for i, nv := range args {
		vals[i] = nv.Value
	}
	return vals
}

type closeStmtRows struct {
	driver.Rows
	stmt driver.Stmt
}

func (r *closeStmtRows) Close() error {
	err := r.Rows.Close()
	if sErr := r.stmt.Close(); err == nil {
		err = sErr
	}
	return err
}

func (s *rebindStmt) Query(args []driver.Value) (driver.Rows, error) {
	if s.counter != nil {
		s.counter.Add(1)
	}
	//lint:ignore SA1019 fallback for drivers implementing legacy Stmt.Query
	return s.Stmt.Query(args)
}

func (s *rebindStmt) Exec(args []driver.Value) (driver.Result, error) {
	if s.counter != nil {
		s.counter.Add(1)
	}
	//lint:ignore SA1019 fallback for drivers implementing legacy Stmt.Exec
	return s.Stmt.Exec(args)
}

func (s *rebindStmt) CheckNamedValue(nv *driver.NamedValue) error {
	if cnv, ok := s.Stmt.(driver.NamedValueChecker); ok {
		return cnv.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}
