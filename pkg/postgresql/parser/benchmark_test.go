package parser

import "testing"

func BenchmarkParsePostgreSQLComplexSelect(b *testing.B) {
	const query = `WITH recent AS MATERIALIZED (
  SELECT tenant_id, account_id, created_at, amount
  FROM ledger.entries
  WHERE tenant_id = 7 AND created_at >= DATE '2026-01-01'
)
SELECT DISTINCT ON (a.id) a.id, r.amount,
       row_number() OVER (PARTITION BY a.tenant_id ORDER BY r.created_at DESC)
FROM accounts a
JOIN LATERAL (
  SELECT amount, created_at FROM recent r
  WHERE r.account_id = a.id
  ORDER BY created_at DESC NULLS LAST LIMIT 5
) r ON true
WHERE a.active IS TRUE
ORDER BY a.id, r.created_at DESC NULLS LAST`
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := Parse(query); err != nil {
			b.Fatal(err)
		}
	}
}
