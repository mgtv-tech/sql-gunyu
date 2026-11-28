package mysql

import (
	"context"
	"database/sql"
	"errors"
	"time"

	gomysql "github.com/go-sql-driver/mysql"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

// ErrAgentClosed means the Agent no longer accepts requests.
var ErrAgentClosed = errors.New("MySQL Agent is closed")

// ErrConnectionNotConfigured means no online connection was configured.
var ErrConnectionNotConfigured = errors.New("MySQL connection is not configured")

type onlineResources struct {
	db            *gorm.DB
	canonicalizer relation.Canonicalizer
	server        analysis.ServerVersion
}

func (r *onlineResources) close() {
	if r != nil && r.db != nil {
		if conn, err := r.db.DB(); err == nil {
			_ = conn.Close()
		}
	}
}

// Connect initializes the read-only connection and version profile under ctx.
// Online requests also initialize the same resources on demand.
func (a *Agent) Connect(ctx context.Context) error {
	if err := a.accept(ctx); err != nil {
		return err
	}
	defer a.active.Done()
	return a.ensureOnline(ctx)
}

func (a *Agent) accept(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a == nil {
		return ErrAgentClosed
	}
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	if a.closeDone != nil {
		return ErrAgentClosed
	}
	a.active.Add(1)
	return nil
}

// ensureOnline is called only by an admitted request. Publication is atomic;
// Close waits for admitted requests, including the initializer, to leave.
func (a *Agent) ensureOnline(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		a.lifecycleMu.Lock()
		if a.closeDone != nil {
			a.lifecycleMu.Unlock()
			return ErrAgentClosed
		}
		if a.db != nil {
			a.lifecycleMu.Unlock()
			return nil
		}
		if a.dsn == "" && a.openResources == nil {
			a.lifecycleMu.Unlock()
			return ErrConnectionNotConfigured
		}
		if pending := a.initializing; pending != nil {
			a.lifecycleMu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-pending:
				continue
			}
		}
		if time.Now().Before(a.retryAfter) {
			err := a.initErr
			a.lifecycleMu.Unlock()
			return err
		}
		pending := make(chan struct{})
		a.initializing = pending
		open := a.openResources
		if open == nil {
			open = openOnlineResources
		}
		a.lifecycleMu.Unlock()

		return a.initializeOnline(ctx, pending, open)
	}
}

func (a *Agent) initializeOnline(ctx context.Context, pending chan struct{}, open func(context.Context, string) (*onlineResources, error)) error {
	// Notify even on panic, but only after unpublished resources have been freed.
	// The panic continues to the caller; it is not a connection failure.
	defer func() {
		a.lifecycleMu.Lock()
		a.initializing = nil
		close(pending)
		a.lifecycleMu.Unlock()
	}()
	var resources *onlineResources
	var cache *cost.SharedOptimizationCache
	var tableCache *db.TableInfoLayeredCache
	published := false
	defer func() {
		if !published {
			resources.close()
			if tableCache != nil {
				tableCache.Close()
			}
		}
	}()
	var err error
	resources, err = open(ctx, a.dsn)
	if err == nil && a.opts != nil && a.opts.optimizationCache != nil {
		cache, err = cost.NewSharedOptimizationCache(a.opts.optimizationCache)
	}
	if err == nil && a.opts != nil && !a.opts.disableTableCache {
		tableCache = db.NewTableInfoLayeredCacheWithCanonicalizer(a.opts.tableCache, resources.canonicalizer)
	}
	if err == nil {
		err = ctx.Err()
	}
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	if a.closeDone != nil {
		return ErrAgentClosed
	}
	if err != nil {
		// Cancellation belongs to the initiating caller, not to healthy waiters.
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			a.retryAfter = time.Now().Add(250 * time.Millisecond)
		}
		err = &analysis.AnalysisError{Code: analysis.ErrProviderUnavailable, Engine: analysis.EngineMySQL, Stage: analysis.StageMetadata, Message: "MySQL online resources unavailable", Cause: err}
		a.initErr = err
		return err
	}
	a.db, a.server = resources.db, resources.server
	a.canonicalizer, a.canonicalizerSet = resources.canonicalizer, true
	a.optimizationCache, a.tableCache = cache, tableCache
	a.initErr, a.retryAfter = nil, time.Time{}
	published = true
	return nil
}

func parseSafeMySQLDSN(dsn string) (*gomysql.Config, error) {
	config, err := gomysql.ParseDSN(dsn)
	if err != nil {
		return nil, err
	}
	// Always disable multi-statement execution and client-side local file reads
	// regardless of caller DSN flags to preserve read-only analysis boundaries.
	config.MultiStatements = false
	config.AllowAllFiles = false
	// The catalog scans CREATE_TIME and UPDATE_TIME into sql.NullTime.
	config.ParseTime = true
	return config, nil
}

func openOnlineResources(ctx context.Context, dsn string) (*onlineResources, error) {
	config, err := parseSafeMySQLDSN(dsn)
	if err != nil {
		return nil, err
	}
	connector, err := gomysql.NewConnector(config)
	if err != nil {
		return nil, err
	}
	pool := sql.OpenDB(connector)
	ok := false
	defer func() {
		if !ok {
			_ = pool.Close()
		}
	}()
	pool.SetMaxOpenConns(5)
	pool.SetMaxIdleConns(1)
	pool.SetConnMaxIdleTime(2 * time.Minute)
	pool.SetConnMaxLifetime(time.Hour)
	// GORM's automatic ping/version discovery does not carry the request context.
	conn, err := gorm.Open(gormmysql.New(gormmysql.Config{Conn: pool, SkipInitializeWithVersion: true}), &gorm.Config{DisableAutomaticPing: true, Logger: logger.Discard})
	if err != nil {
		return nil, err
	}
	if err = pool.PingContext(ctx); err != nil {
		return nil, err
	}
	canonicalizer, err := db.GetRelationCanonicalizer(ctx, conn)
	if err != nil {
		return nil, err
	}
	var raw string
	if err = pool.QueryRowContext(ctx, "SELECT VERSION()").Scan(&raw); err != nil {
		return nil, err
	}
	version := util.ParseVersion(raw)
	if version.Major == 0 {
		return nil, errors.New("invalid MySQL server version")
	}
	ok = true
	return &onlineResources{db: conn, canonicalizer: canonicalizer, server: analysis.ServerVersion{Raw: raw, Num: version.Major*10000 + version.Minor*100 + version.Patch, Major: version.Major, Minor: version.Minor}}, nil
}
