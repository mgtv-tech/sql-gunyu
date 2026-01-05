package explain

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/explain"
)

type IndexSuggestions struct {
	Suggestions []*IndexSuggestion `json:"suggestions"`
}

type IndexSuggestion struct {
	Schema    string                          `json:"schema"`
	Table     string                          `json:"table"`
	RawTable  string                          `json:"raw_table"`
	Diagnosis []string                        `json:"diagnosis"`
	Optimize  []*IndexSuggestionOptimizeIndex `json:"optimize"`
	TableInfo IndexSuggestionTableInfo        `json:"table_info"`
	Warnings  []string                        `json:"warnings"`
}

type IndexSuggestionTableInfo struct {
	Rows    int64    `json:"rows"`
	Columns []string `json:"columns"`
	Indexes []string `json:"indexes"`
}
type IndexSuggestionOptimizeIndex struct {
	Problem string   `json:"problem"`
	Text    []string `json:"text"` // The elements are in an OR relationship.
	SQL     []string `json:"sql"`  // The elements are in an OR relationship.
}

func newIndexSuggestionOptimizeIndex() *IndexSuggestionOptimizeIndex {
	return &IndexSuggestionOptimizeIndex{
		Text: []string{},
		SQL:  []string{},
	}
}
func newIndexSuggestion(table string, lang string) *IndexSuggestion {
	return &IndexSuggestion{
		Table: table,
	}
}

func SuggestTableIndex(ctx *db.DBContext, table *explain.SQLAbstractTable, suggestion *IndexSuggestions) {

}

func suggestSingleTableIndex(ctx *db.DBContext, table *explain.SQLAbstractTable, suggestion *IndexSuggestions) {

}
