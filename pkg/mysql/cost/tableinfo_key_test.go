package cost

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

func tableKey(table string) relation.Key {
	return relation.Key{Database: "test", Table: table}
}

func keyedTableInfos(infos map[string]*db.TableInfo) map[relation.Key]*db.TableInfo {
	if infos == nil {
		return nil
	}
	out := make(map[relation.Key]*db.TableInfo, len(infos))
	for name, info := range infos {
		database := "test"
		if info != nil && info.Meta != nil && info.Meta.Schema != "" {
			database = info.Meta.Schema
		} else if info != nil && info.Stats != nil && info.Stats.Database != "" {
			database = info.Stats.Database
		}
		out[relation.Key{Database: database, Table: name}] = info
	}
	return out
}
