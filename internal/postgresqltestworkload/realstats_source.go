package postgresqltestworkload

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
)

// RealStatsMigrationCase preserves one SELECT and proposed index from the
// MySQL real-statistics suite. Its oracle concerns relational results, not
// MySQL cost ratios, PostgreSQL planner adoption, or execution speed.
type RealStatsMigrationCase struct {
	ID           string     `json:"id"`
	SourceFile   string     `json:"source_file"`
	Source       string     `json:"source"`
	OriginalSQL  string     `json:"original_sql"`
	SQL          string     `json:"sql"`
	ExpectedRows [][]string `json:"-"`
	Ordered      bool       `json:"ordered"`
	IndexColumns []string   `json:"index_columns"`
	NativeNodes  []string   `json:"native_nodes"`
	Adaptation   string     `json:"adaptation"`
}

//go:embed testdata/mysql_realstats.json
var mysqlRealStatsData []byte

// RealStatsMigrationCases returns isolated SQL contracts with independently
// computed Go row oracles. The oracle never parses SQL or consumes a database
// result: explicit predicates, group counters and rational arithmetic operate
// on the deterministic seed. Numeric AVG values retain 16 decimal places, and
// timestamps use database/sql's RFC3339 string representation.
func RealStatsMigrationCases() []RealStatsMigrationCase {
	var result []RealStatsMigrationCase
	if err := json.Unmarshal(mysqlRealStatsData, &result); err != nil {
		panic(err)
	}
	seed := realStatsMigrationSeed()
	for i := range result {
		result[i].ExpectedRows = realStatsMigrationOracle(i+1, seed)
	}
	return result
}

// RealStatsMigrationSeedCount is the exact nonempty seed cardinality to assert
// before running any native EXPLAIN or SELECT contract.
func RealStatsMigrationSeedCount() int { return 3760 }

// RealStatsMigrationSetupSQL creates only the original five-column table and
// deterministic rows in the caller's disposable schema. Unlike the source's
// NOT NULL predicates, nullable columns also exercise three-valued logic.
// There is no name column in the source table or any of these 43 SELECTs.
// Collation C gives the synthetic city labels a reproducible bytewise order.
// No schema, search_path, clock-derived value, ANALYZE or secondary index is
// created here; the native harness owns isolation, statistics and index tests.
func RealStatsMigrationSetupSQL() []string {
	result := []string{`CREATE TABLE cost_test_users (id integer PRIMARY KEY, age integer, city varchar(50) COLLATE "C", status smallint, created_at timestamp)`}
	seed := realStatsMigrationSeed()
	const batchSize = 500
	for offset := 0; offset < len(seed); offset += batchSize {
		end := offset + batchSize
		if end > len(seed) {
			end = len(seed)
		}
		values := make([]string, 0, end-offset)
		for _, row := range seed[offset:end] {
			city, created := "NULL", "NULL"
			if !row.cityNull {
				city = "'" + strings.ReplaceAll(row.city, "'", "''") + "'"
			}
			if !row.createdNull {
				created = "'2024-01-01 00:00:00'"
			}
			age, status := "NULL", "NULL"
			if !row.ageNull {
				age = strconv.Itoa(row.age)
			}
			if !row.statusNull {
				status = strconv.Itoa(row.status)
			}
			values = append(values, fmt.Sprintf("(%d,%s,%s,%s,%s)", row.id, age, city, status, created))
		}
		result = append(result, "INSERT INTO cost_test_users (id,age,city,status,created_at) VALUES "+strings.Join(values, ","))
	}
	return result
}

type realStatsSeedRow struct {
	id, age, status                            int
	city                                       string
	ageNull, cityNull, statusNull, createdNull bool
}

func realStatsMigrationSeed() []realStatsSeedRow {
	cities := []string{"Beijing", "Shanghai", "Guangzhou", "Shenzhen", "Hangzhou", "Nanjing", "Chengdu", "Wuhan", "Xian", "Chongqing"}
	rows := make([]realStatsSeedRow, 0, RealStatsMigrationSeedCount())
	add := func(row realStatsSeedRow) {
		row.id = len(rows) + 1
		rows = append(rows, row)
	}
	// Independent dimensions include every equality/range boundary in the SQL.
	for _, city := range cities {
		for age := 0; age <= 100; age++ {
			for status := 0; status <= 2; status++ {
				add(realStatsSeedRow{age: age, city: city, status: status})
			}
		}
	}
	// Duplicate projected values and unequal averages (75/25 rather than 50)
	// make COUNT/AVG sorting observable. Id remains the only unique row key.
	for _, extra := range []struct {
		city string
		age  int
	}{{"Shanghai", 100}, {"Guangzhou", 0}} {
		for repeat := 0; repeat < 101; repeat++ {
			for status := 0; status <= 2; status++ {
				add(realStatsSeedRow{city: extra.city, age: extra.age, status: status})
			}
		}
	}
	for _, city := range cities {
		add(realStatsSeedRow{city: city, ageNull: true, statusNull: true, createdNull: true})
	}
	add(realStatsSeedRow{cityNull: true, age: 0, status: 1})
	add(realStatsSeedRow{cityNull: true, age: 100, status: 1})
	add(realStatsSeedRow{cityNull: true, ageNull: true, statusNull: true, createdNull: true})
	// Exact HAVING thresholds must be rejected by >100 and >10 respectively.
	for i := 0; i < 100; i++ {
		add(realStatsSeedRow{city: "Boundary100", age: 25, status: 1})
	}
	for i := 0; i < 10; i++ {
		add(realStatsSeedRow{city: "Boundary10", age: 75, status: 2})
	}
	add(realStatsSeedRow{city: "OnlyNull", ageNull: true, statusNull: true, createdNull: true})
	return rows
}

func realStatsMigrationOracle(ordinal int, seed []realStatsSeedRow) [][]string {
	selected := make([]realStatsSeedRow, 0)
	for _, row := range seed {
		if realStatsMatches(ordinal, row) {
			selected = append(selected, row)
		}
	}
	if ordinal >= 24 && ordinal <= 30 || ordinal >= 38 {
		return realStatsAggregateOracle(ordinal, selected)
	}
	if ordinal >= 31 {
		sort.Slice(selected, func(i, j int) bool {
			a, b := selected[i], selected[j]
			if ordinal == 35 || ordinal == 36 || ordinal == 37 {
				if order := realStatsNullableStringCompare(a.city, a.cityNull, b.city, b.cityNull); order != 0 {
					return order < 0
				}
			}
			if ordinal != 37 {
				order := realStatsNullableIntCompare(a.age, a.ageNull, b.age, b.ageNull)
				if order != 0 {
					if ordinal == 32 || ordinal == 36 {
						return order > 0 // DESC defaults to NULLS FIRST.
					}
					return order < 0
				}
			}
			return a.id < b.id
		})
	}
	if ordinal == 34 && len(selected) > 100 {
		selected = selected[:100]
	}
	result := make([][]string, 0, len(selected))
	for _, row := range selected {
		created := "2024-01-01T00:00:00Z"
		if row.createdNull {
			created = DiversityNull
		}
		result = append(result, []string{strconv.Itoa(row.id), realStatsNullableInt(row.age, row.ageNull), realStatsNullableString(row.city, row.cityNull), realStatsNullableInt(row.status, row.statusNull), created})
	}
	return result
}

func realStatsMatches(ordinal int, row realStatsSeedRow) bool {
	age := func(low, high int) bool { return !row.ageNull && row.age >= low && row.age <= high }
	city := func(value string) bool { return !row.cityNull && row.city == value }
	status := func(value int) bool { return !row.statusNull && row.status == value }
	switch ordinal {
	case 1:
		return age(25, 25)
	case 2:
		return age(81, 100)
	case 3:
		return age(20, 30)
	case 4:
		return city("Beijing") && age(25, 25)
	case 5:
		return city("Shanghai") && age(51, 100)
	case 6:
		return city("Guangzhou") && age(30, 60)
	case 7:
		return status(1) && age(50, 50)
	case 8:
		return status(0) && age(0, 29)
	case 9:
		return city("Beijing") && status(1) && age(71, 100)
	case 10:
		return city("Beijing") || city("Shanghai") || city("Guangzhou")
	case 11:
		return (status(0) || status(1)) && age(61, 100)
	case 12:
		return age(20, 40)
	case 13:
		return !row.statusNull && row.status != 2 && age(51, 100)
	case 14:
		return city("Shenzhen") && (status(0) || status(1)) && age(25, 75)
	case 15:
		return age(0, 9) || age(91, 100)
	case 16:
		return city("Beijing") || status(0)
	case 17:
		return city("Beijing") && age(1, 1) && status(0)
	case 18:
		return age(2, 100)
	case 19:
		return city("Hangzhou")
	case 20:
		return city("Nanjing") && age(51, 100)
	case 21:
		return city("Chengdu") && status(1) && age(30, 70)
	case 22:
		return city("Wuhan") && age(81, 100) || status(2)
	case 23:
		return (city("Beijing") || city("Shanghai")) && (status(0) || status(1))
	case 26, 34, 40:
		return status(1)
	case 30, 37:
		return age(51, 100)
	case 33:
		return city("Beijing")
	case 43:
		return age(20, 60)
	default:
		return true
	}
}

type realStatsGroupKey struct {
	city                          string
	age, status                   int
	cityNull, ageNull, statusNull bool
}

type realStatsGroup struct {
	key                            realStatsGroupKey
	count, ageCount, sum, min, max int
}

func realStatsAggregateOracle(ordinal int, rows []realStatsSeedRow) [][]string {
	groups := map[realStatsGroupKey]*realStatsGroup{}
	for _, row := range rows {
		key := realStatsGroupKey{city: row.city, cityNull: row.cityNull}
		if ordinal == 25 {
			key = realStatsGroupKey{age: row.age, ageNull: row.ageNull}
		}
		if ordinal == 27 || ordinal == 41 {
			key.status, key.statusNull = row.status, row.statusNull
		}
		group := groups[key]
		if group == nil {
			group = &realStatsGroup{key: key}
			groups[key] = group
		}
		group.count++
		if !row.ageNull {
			if group.ageCount == 0 || row.age < group.min {
				group.min = row.age
			}
			if group.ageCount == 0 || row.age > group.max {
				group.max = row.age
			}
			group.sum += row.age
			group.ageCount++
		}
	}
	ordered := make([]*realStatsGroup, 0, len(groups))
	for _, group := range groups {
		if ordinal == 29 && group.count <= 100 || ordinal == 30 && group.count <= 10 {
			continue
		}
		ordered = append(ordered, group)
	}
	sort.Slice(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if ordinal == 39 || ordinal == 40 || ordinal == 43 {
			if a.count != b.count {
				return a.count > b.count
			}
		}
		if ordinal == 42 {
			if (a.ageCount == 0) != (b.ageCount == 0) {
				return a.ageCount == 0 // AVG DESC defaults to NULLS FIRST.
			}
			if left, right := a.sum*b.ageCount, b.sum*a.ageCount; left != right {
				return left > right
			}
		}
		if ordinal == 25 {
			return realStatsNullableIntCompare(a.key.age, a.key.ageNull, b.key.age, b.key.ageNull) < 0
		}
		if order := realStatsNullableStringCompare(a.key.city, a.key.cityNull, b.key.city, b.key.cityNull); order != 0 {
			return order < 0
		}
		return realStatsNullableIntCompare(a.key.status, a.key.statusNull, b.key.status, b.key.statusNull) < 0
	})
	result := make([][]string, 0, len(ordered))
	for _, group := range ordered {
		row := []string{realStatsNullableString(group.key.city, group.key.cityNull)}
		if ordinal == 25 {
			row[0] = realStatsNullableInt(group.key.age, group.key.ageNull)
		}
		if ordinal == 27 || ordinal == 41 {
			row = append(row, realStatsNullableInt(group.key.status, group.key.statusNull))
		}
		average := DiversityNull
		if group.ageCount > 0 {
			average = big.NewRat(int64(group.sum), int64(group.ageCount)).FloatString(16)
		}
		if ordinal == 28 {
			row = append(row, average, realStatsNullableInt(group.max, group.ageCount == 0), realStatsNullableInt(group.min, group.ageCount == 0))
		} else {
			row = append(row, strconv.Itoa(group.count))
			if ordinal == 42 {
				row = append(row, average)
			}
		}
		result = append(result, row)
	}
	return result
}

func realStatsNullableInt(value int, null bool) string {
	if null {
		return DiversityNull
	}
	return strconv.Itoa(value)
}

func realStatsNullableString(value string, null bool) string {
	if null {
		return DiversityNull
	}
	return value
}

func realStatsNullableIntCompare(a int, aNull bool, b int, bNull bool) int {
	if aNull || bNull {
		if aNull == bNull {
			return 0
		}
		if aNull {
			return 1 // ASC defaults to NULLS LAST.
		}
		return -1
	}
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func realStatsNullableStringCompare(a string, aNull bool, b string, bNull bool) int {
	if aNull || bNull {
		return realStatsNullableIntCompare(0, aNull, 0, bNull)
	}
	return strings.Compare(a, b)
}
