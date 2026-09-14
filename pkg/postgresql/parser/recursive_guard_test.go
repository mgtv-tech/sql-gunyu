package parser

import "testing"

func TestRecursiveGuardMustMatchStepDirection(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		guarded   bool
	}{
		{"increment upper bound", `WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r WHERE n<10) SELECT * FROM r`, true},
		{"increment lower bound does not terminate", `WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r WHERE n>0) SELECT * FROM r`, false},
		{"decrement lower bound", `WITH RECURSIVE r(n) AS (SELECT 10 UNION ALL SELECT n-1 FROM r WHERE n>0) SELECT * FROM r`, true},
		{"decrement upper bound does not terminate", `WITH RECURSIVE r(n) AS (SELECT 10 UNION ALL SELECT n-1 FROM r WHERE n<20) SELECT * FROM r`, false},
		{"ambiguous expression", `WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT abs(n)+1 FROM r WHERE n<10) SELECT * FROM r`, false},
		{"zero step", `WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+0 FROM r WHERE n<10) SELECT * FROM r`, false},
		{"unknown step", `WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+n FROM r WHERE n<10) SELECT * FROM r`, false},
		{"reversed upper bound", `WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+2 FROM r WHERE 10>=n) SELECT * FROM r`, true},
		{"reversed lower bound", `WITH RECURSIVE r(n) AS (SELECT 10 UNION ALL SELECT n-2 FROM r WHERE 0<=n) SELECT * FROM r`, true},
		{"commuted addition", `WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT 2+n FROM r WHERE n<10) SELECT * FROM r`, true},
		{"reversed subtraction oscillates", `WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT 2-n FROM r WHERE n<10) SELECT * FROM r`, false},
		{"matching qualified alias", `WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT step.n+1 FROM r step WHERE step.n<10) SELECT * FROM r`, true},
		{"seed output alias", `WITH RECURSIVE r AS (SELECT 1 AS n UNION ALL SELECT n+1 FROM r WHERE n<10) SELECT * FROM r`, true},
		{"step updates different output column", `WITH RECURSIVE r(n,m) AS (SELECT 1,1 UNION ALL SELECT n,m+1 FROM r WHERE n<10) SELECT * FROM r`, false},
		{"step reads different state column", `WITH RECURSIVE r(n,m) AS (SELECT 1,1 UNION ALL SELECT m+1,n FROM r WHERE n<10) SELECT * FROM r`, false},
		{"disjunction bypasses bound", `WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r WHERE n<10 OR n>0) SELECT * FROM r`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statement, err := Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			warnings := 0
			for _, fact := range statement.StaticAuditFacts {
				if fact.Kind == "RECURSIVE_CTE_WITHOUT_GUARD" {
					warnings++
					if fact.Clause != "WITH" || fact.QueryBlockID != 0 || tc.sql[fact.Location.StartOffset:fact.Location.EndOffset] != "r" {
						t.Fatalf("invalid guard fact: %#v", fact)
					}
				}
			}
			want := 1
			if tc.guarded {
				want = 0
			}
			if warnings != want {
				t.Fatalf("guard warnings=%d, want %d", warnings, want)
			}
		})
	}
}
