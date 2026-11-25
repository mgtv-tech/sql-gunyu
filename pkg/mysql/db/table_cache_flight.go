package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/internal/reqtrace"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/relation"
)

type tableInfoLoadCall struct {
	done          chan struct{}
	startGen      uint64
	resultGen     uint64
	info          *TableInfo
	sharedSamples []*PageSample
	baseVersion   uint64
	sampleRev     uint64
	err           error
	aborted       bool
}

// tableBaseUpgradePolicy describes whether a write is upgrading an existing
// base-only metadata snapshot and must preserve its expiry and version identity.
type tableBaseUpgradePolicy struct {
	preserveBaseExpiry  bool
	expectedBaseVersion uint64
	enforceBaseVersion  bool
}

type tableLoadOptions struct {
	detail        tableInfoDetail
	borrowSamples bool
	// startGen is the caller's observed table generation when hasStartGen is
	// true; otherwise loadTableInfo reads the current table generation.
	startGen    uint64
	hasStartGen bool
	baseUpgrade func() tableBaseUpgradePolicy
	loader      func(attemptGen uint64) (*TableInfo, error)
}

func (c *TableInfoLayeredCache) evictStaleLoadCalls(encoded string, minGen uint64) {
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	for _, d := range [...]tableInfoDetail{tableInfoDetailBase, tableInfoDetailStats, tableInfoDetailSamples} {
		flightKey := fmt.Sprintf("%s:%d", encoded, d)
		if existing := c.loadCalls[flightKey]; existing != nil && existing.startGen < minGen {
			delete(c.loadCalls, flightKey)
		}
	}
}

func (c *TableInfoLayeredCache) loadTableInfo(
	ctx context.Context,
	key relation.Key,
	opts tableLoadOptions,
) (*TableInfo, uint64, error) {
	startGen := opts.startGen
	if c == nil {
		info, err := opts.loader(startGen)
		return info, startGen, err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	encoded := key.Encode()
	if !opts.hasStartGen {
		startGen = c.tableGeneration(encoded)
	}
	detail := opts.detail
	borrowSamples := opts.borrowSamples
	flightKey := fmt.Sprintf("%s:%d", encoded, detail)
	trace := reqtrace.FromContext(ctx)
	var call *tableInfoLoadCall
	for {
		if err := ctx.Err(); err != nil {
			return nil, startGen, err
		}
		c.loadMu.Lock()
		if existing := c.loadCalls[flightKey]; existing != nil && existing.startGen >= startGen {
			c.loadMu.Unlock()
			var waitStart time.Time
			if trace != nil {
				waitStart = time.Now()
			}
			select {
			case <-ctx.Done():
				if trace != nil {
					trace.AddSingleflightWait("follower", time.Since(waitStart))
				}
				return nil, startGen, ctx.Err()
			case <-existing.done:
				if trace != nil {
					trace.AddSingleflightWait("follower", time.Since(waitStart))
				}
				if existing.aborted {
					if err := ctx.Err(); err != nil {
						return nil, startGen, err
					}
					startGen = c.tableGeneration(encoded)
					continue
				}
				if ctx.Err() == nil && (errors.Is(existing.err, context.Canceled) || errors.Is(existing.err, context.DeadlineExceeded)) {
					startGen = c.tableGeneration(encoded)
					continue
				}
				return materializeLoadCallResult(existing, detail, borrowSamples), existing.resultGen, existing.err
			}
		}
		call = &tableInfoLoadCall{done: make(chan struct{}), startGen: startGen, resultGen: startGen}
		c.loadCalls[flightKey] = call
		c.loadMu.Unlock()
		if trace != nil {
			trace.RecordSingleflightRole("leader")
		}
		break
	}

	// Always release the flight entry and wake waiting followers, even if loader
	// panics or exits abnormally; the panic continues to the leader's caller.
	completed := false
	defer func() {
		if !completed {
			call.aborted = true
		}
		c.loadMu.Lock()
		defer c.loadMu.Unlock()
		if c.loadCalls[flightKey] == call {
			delete(c.loadCalls, flightKey)
		}
		close(call.done)
	}()

	// The leader performs the load synchronously. This keeps a request-pinned
	// connection inside its gorm.Connection callback until all of its database
	// work has stopped, while followers may still cancel independently.
	wantSamples := detail == tableInfoDetailSamples
	if base, pages, hasSampleEntry, snapGen := c.readTableInfoSnapshotWithGeneration(encoded, time.Now(), wantSamples); base != nil {
		satisfied := false
		switch detail {
		case tableInfoDetailBase:
			satisfied = tableInfoHasBaseMetadata(base)
		case tableInfoDetailStats:
			satisfied = base.Meta != nil && base.Stats != nil
		case tableInfoDetailSamples:
			satisfied = base.Meta != nil && base.Stats != nil && hasSampleEntry
		}
		if satisfied {
			call.resultGen = snapGen
			call.info = cloneTableInfoWithSamples(base, false)
			call.baseVersion = base.baseVersion
			if wantSamples && hasSampleEntry {
				call.sharedSamples = pages
				call.sampleRev = base.sampleRevision
				call.info.sampleRevision = base.sampleRevision
				call.info.Stats.samplesCollected = true
			} else {
				call.info.sampleRevision = 0
			}
		}
	}
	if call.info == nil {
		call.resultGen = startGen
		call.info, call.err = opts.loader(startGen)
		if call.err == nil && call.info != nil {
			var upgrade tableBaseUpgradePolicy
			if opts.baseUpgrade != nil {
				upgrade = opts.baseUpgrade()
			}
			written := c.setTableInfoMonotonic(key, call.info, startGen, upgrade)
			loaded := *call.info
			loaded.baseVersion = written.baseVersion
			loaded.sampleRevision = written.sampleRevision
			call.info = &loaded
			call.baseVersion = written.baseVersion
			call.sampleRev = written.sampleRevision
			call.sharedSamples = written.storedPages
		}
	}

	result := materializeLoadCallResult(call, detail, borrowSamples)
	completed = true
	return result, call.resultGen, call.err
}

func materializeLoadCallResult(call *tableInfoLoadCall, detail tableInfoDetail, borrowSamples bool) *TableInfo {
	if call == nil || call.info == nil {
		return nil
	}
	if borrowSamples && call.sampleRev > 0 && call.info.Stats != nil {
		out := cloneTableInfoWithSamples(call.info, false)
		out.sampleRevision = call.sampleRev
		out.Stats.PageSamples = call.sharedSamples
		out.Stats.samplesCollected = true
		return out
	}
	if detail < tableInfoDetailSamples {
		out := cloneTableInfoWithSamples(call.info, false)
		out.sampleRevision = 0
		return out
	}
	if call.sampleRev > 0 && call.info.Stats != nil {
		out := cloneTableInfoWithSamples(call.info, false)
		out.sampleRevision = call.sampleRev
		out.Stats.PageSamples = clonePageSamples(call.sharedSamples)
		out.Stats.samplesCollected = true
		return out
	}
	out := cloneTableInfoWithSamples(call.info, true)
	out.sampleRevision = 0
	return out
}
