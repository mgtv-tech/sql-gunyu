package db

import "github.com/mgtv-tech/sql-gunyu/pkg/util"

// SemijoinSwitch identifies a session switch governing a semijoin plan.
type SemijoinSwitch uint8

const (
	// SemijoinTransform controls transformation of subquery predicates.
	SemijoinTransform SemijoinSwitch = 1 << iota
	// SemijoinFirstMatch enables FirstMatch in the semijoin nest.
	SemijoinFirstMatch
	// SemijoinLooseScan enables ordered group elimination.
	SemijoinLooseScan
	// SemijoinWeedout enables DuplicateWeedout.
	SemijoinWeedout
	// SemijoinMaterialize enables materialization strategies.
	SemijoinMaterialize
	// SemijoinBuffer enables the physical hash semijoin on MySQL 8.0.20+.
	SemijoinBuffer
)

var semijoinSwitchNames = map[string]SemijoinSwitch{
	"semijoin": SemijoinTransform, "firstmatch": SemijoinFirstMatch,
	"loosescan": SemijoinLooseScan, "duplicateweedout": SemijoinWeedout,
	"materialization": SemijoinMaterialize, "block_nested_loop": SemijoinBuffer,
	"hash_join": SemijoinBuffer,
}

func (d *DBContext) optimizerSession() optimizerSession {
	if s, ok := d.ensureOptimizerSession(); ok && s.switches != nil {
		return s
	}
	var version *util.MySQLVersion
	if d != nil {
		version = &d.Version
	}
	return optimizerSession{switches: DefaultOptimizerSwitchesFor(version)}
}

func (d *DBContext) ensureOptimizerSession() (optimizerSession, bool) {
	if d == nil || !d.HasOnlineSession() {
		return optimizerSession{}, false
	}
	if d.db == nil || d.sessionDetached {
		if !d.optimizerSessionLoaded.Load() {
			// Online session whose session-level switches were not loaded
			// before detaching the pinned connection: report live=true with
			// unknown switches so consumers never substitute another session's
			// cached TableInfo.Stats.OptimizerSwitches.
			return optimizerSession{}, true
		}
		return d.optimizerSessionVal, true
	}
	d.optimizerSessionOnce.Do(func() {
		d.optimizerSessionVal = readOptimizerSessionWithContext(d.Context, d.db, &d.Version)
		d.optimizerSessionLoaded.Store(true)
	})
	return d.optimizerSessionVal, d.optimizerSessionLoaded.Load()
}

// SessionSemijoinSwitches returns the pinned request's switches. A disconnected
// analysis uses its recorded table statistics instead. Failed or unloaded reads
// on a live session return (OptimizerSwitches{}, true) with unknown switch bits
// and never substitute another session's capture.
func (d *DBContext) SessionSemijoinSwitches() (OptimizerSwitches, bool) {
	session, ok := d.ensureOptimizerSession()
	if !ok {
		return OptimizerSwitches{}, false
	}
	if session.switches == nil {
		return OptimizerSwitches{}, true
	}
	return *session.switches, true
}

// SessionMaxHeapTableSize returns the pinned session's weedout planning budget.
// A failed live read returns (0, true); cached statistics from other sessions
// cannot replace missing evidence about this connection.
func (d *DBContext) SessionMaxHeapTableSize() (uint64, bool) {
	session, ok := d.ensureOptimizerSession()
	if !ok {
		return 0, false
	}
	return session.heapBytes, true
}
