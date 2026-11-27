package postgresql

import (
	"context"
	"errors"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	pgnative "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/cost/native_hypopg"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
)

// ErrAgentClosed means the PostgreSQL agent no longer admits requests.
var ErrAgentClosed = errors.New("PostgreSQL AnalysisAgent is closed")

// ErrConnectionNotConfigured means an online request has no configured DSN.
var ErrConnectionNotConfigured = errors.New("PostgreSQL connection is not configured")

// Connect explicitly initializes the read-only connection and version profile.
// It is optional: Analyze, Explain and NativeExplain initialize on demand.
func (agent *AnalysisAgent) Connect(ctx context.Context) error {
	if err := agent.accept(ctx); err != nil {
		return err
	}
	defer agent.active.Done()
	return agent.ensureOnline(ctx)
}

// onlineResources owns an unpublished connection and its versioned identity.
// Nothing becomes visible on the agent until all initialization succeeds.
type onlineResources struct {
	agent     *AnalysisAgent
	closePool func()
}

func (resources *onlineResources) close() {
	if resources != nil && resources.closePool != nil {
		resources.closePool()
	}
}

func (agent *AnalysisAgent) accept(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if agent == nil {
		return ErrAgentClosed
	}
	agent.lifecycleMu.Lock()
	defer agent.lifecycleMu.Unlock()
	if agent.closeDone != nil {
		return ErrAgentClosed
	}
	agent.active.Add(1)
	return nil
}

// ensureOnline runs only inside an admitted request. A cancelled leader releases
// healthy waiters; a failed connection has a short, bounded retry backoff.
func (agent *AnalysisAgent) ensureOnline(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		agent.lifecycleMu.Lock()
		if agent.closeDone != nil {
			agent.lifecycleMu.Unlock()
			return ErrAgentClosed
		}
		if agent.store != nil {
			agent.lifecycleMu.Unlock()
			return nil
		}
		if agent.dsn == "" && agent.openResources == nil {
			agent.lifecycleMu.Unlock()
			return ErrConnectionNotConfigured
		}
		if pending := agent.initializing; pending != nil {
			agent.lifecycleMu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-pending:
				continue
			}
		}
		if time.Now().Before(agent.retryAfter) {
			err := agent.initErr
			agent.lifecycleMu.Unlock()
			return err
		}
		pending := make(chan struct{})
		agent.initializing = pending
		open := agent.openResources
		if open == nil {
			open = agent.openOnlineResources
		}
		agent.lifecycleMu.Unlock()
		return agent.initializeOnline(ctx, pending, open)
	}
}

func (agent *AnalysisAgent) initializeOnline(ctx context.Context, pending chan struct{}, open func(context.Context, string) (*onlineResources, error)) error {
	// This defer also runs on panic. The original panic propagates unchanged.
	defer func() {
		agent.lifecycleMu.Lock()
		agent.initializing = nil
		close(pending)
		agent.lifecycleMu.Unlock()
	}()
	var resources *onlineResources
	published := false
	defer func() {
		if !published {
			resources.close()
		}
	}()
	resources, err := open(ctx, agent.dsn)
	if err == nil && (resources == nil || resources.agent == nil || resources.agent.store == nil) {
		err = errors.New("PostgreSQL initializer returned incomplete resources")
	}
	if err == nil {
		err = ctx.Err()
	}
	agent.lifecycleMu.Lock()
	defer agent.lifecycleMu.Unlock()
	if agent.closeDone != nil {
		return ErrAgentClosed
	}
	if err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			agent.retryAfter = time.Now().Add(250 * time.Millisecond)
		}
		agent.initErr = &analysis.AnalysisError{Code: analysis.ErrProviderUnavailable, Engine: analysis.EnginePostgreSQL, Stage: analysis.StageMetadata, Message: "PostgreSQL online resources unavailable", Cause: err}
		return agent.initErr
	}
	ready := resources.agent
	agent.store, agent.server, agent.profile = ready.store, ready.server, ready.profile
	agent.capabilities, agent.planningIdentity = ready.capabilities, ready.planningIdentity
	agent.hypoPGProvider, agent.collectDDLCatalog = ready.hypoPGProvider, ready.collectDDLCatalog
	agent.closePool = resources.closePool
	agent.initErr, agent.retryAfter = nil, time.Time{}
	published = true
	return nil
}

func (agent *AnalysisAgent) openOnlineResources(ctx context.Context, dsn string) (*onlineResources, error) {
	store, err := pgdb.Open(ctx, dsn, pgdb.ConnectionConfig{})
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = store.Close()
		}
	}()
	planning, err := store.PlanningContext(ctx)
	if err != nil {
		return nil, err
	}
	ready, err := newAnalysisAgentForVersion(agent.options, planning.ServerVersion, planning.ServerVersionNum)
	if err != nil {
		return nil, err
	}
	ready.store = store
	ready.planningIdentity = planning.Identity(ready.profile.ID, "")
	ready.collectDDLCatalog = func(ctx context.Context, requests []pgdb.DDLRelationRequest, types []string) (*pgdb.DDLCatalog, error) {
		return pgdb.CollectDDLCatalog(ctx, store.SQLDB(), requests, types)
	}
	if agent.options.agentConfig.OptimizationConfig.HypoPGMode != HypoPGDisabled {
		ready.hypoPGProvider = pgnative.NewProvider(pgnative.NewSQLFactory(store.SQLDB()))
	}
	ok = true
	return &onlineResources{agent: ready, closePool: func() { _ = store.Close() }}, nil
}
