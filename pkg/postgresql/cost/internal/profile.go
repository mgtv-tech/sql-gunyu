package internal

import (
	"fmt"

	pgprofile "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/profile"
)

// ModelProfile records the major-version evidence used by one internal model.
// PostgreSQL 16 and 17 currently share the guarded formulas; evidence remains
// explicit so a future major-version difference cannot silently drift.
type ModelProfile struct {
	ID       string
	Major    int
	Revision string
	Evidence string
}

// ProfileFor selects an explicitly supported PostgreSQL cost profile.
func ProfileFor(id string) (ModelProfile, error) {
	switch id {
	case "postgresql/16/v1":
		return ModelProfile{ID: id, Major: 16, Revision: pgprofile.CostModelRevision, Evidence: "postgresql16_hash_join.json"}, nil
	case "postgresql/17/v1":
		return ModelProfile{ID: id, Major: 17, Revision: pgprofile.CostModelRevision, Evidence: "REL_17_10"}, nil
	default:
		return ModelProfile{}, fmt.Errorf("unsupported PostgreSQL internal cost profile %q", id)
	}
}
