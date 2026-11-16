package postgresqltestworkload

import (
	"embed"
	"encoding/json"
)

// MySQLStaticCase retains one source scenario and its reviewed PostgreSQL
// adaptation. Counts and physical occurrences are independently enumerated
// SQL contracts, not snapshots of PostgreSQL analyzer output.
type MySQLStaticCase struct {
	SourceID    string   `json:"source_id"`
	SourceFile  string   `json:"source_file"`
	SQL         string   `json:"sql"`
	Error       string   `json:"error"`
	Kind        string   `json:"kind"`
	QueryBlocks int      `json:"query_blocks"`
	Relations   []string `json:"relations"`
	Rule        string   `json:"rule"`
	Count       int      `json:"count"`
	Family      string   `json:"family"`
	Variant     string   `json:"variant"`
}

//go:embed testdata/mysql_static.json
var mysqlMigrationAssets embed.FS

// MySQLStaticCases returns independently owned copies of all 267 static source
// scenarios. Invalid SQL is intentional and carries a typed rejection contract.
func MySQLStaticCases() []MySQLStaticCase {
	data, err := mysqlMigrationAssets.ReadFile("testdata/mysql_static.json")
	if err != nil {
		panic(err)
	}
	var cases []MySQLStaticCase
	if err := json.Unmarshal(data, &cases); err != nil {
		panic(err)
	}
	return cases
}
