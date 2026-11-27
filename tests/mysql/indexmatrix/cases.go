package indexmatrix

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

const (
	OrdersTop   = "SELECT * FROM orders WHERE tenant_id = 1001 AND status = 'PAID'"
	PriorityTop = OrdersTop + " AND priority >= 90 ORDER BY created_at DESC LIMIT 20"
	EventCold   = "SELECT * FROM events WHERE event_type = 'purchase'"
	EventHot    = "SELECT * FROM events WHERE event_type = 'view'"
)

var (
	FilterKey    = K("orders", "tenant_id", "status", "priority")
	OrderKey     = K("orders", "tenant_id", "status", "created_at")
	PrefixKey    = K("orders", "tenant_id", "status")
	EventKey     = K("events", "event_type")
	UserKey      = K("events", "user_id")
	StatusKey    = K("orders", "status")
	OrderItemKey = K("order_items", "order_id")
)

// Scenario declares a test claim, controlled input and expected evidence.
type Scenario struct {
	Group                                  int
	ID, Claim, Role, Control, Profile, SQL string
	Tables                                 []string
	Keys                                   []Key
	Agent, Component                       bool
	// Access names the relation occurrence used by the item's public checks.
	Access string
	// Expect records the design or evidence being asserted. No modeled
	// numerical result is retained in the manifest.
	Expect   string
	Baseline string
	Budget   int
	FailKey  bool
	Review   *ReviewCase
}

// CatalogID names the base catalog and any existing alternative indexes.
func (s Scenario) CatalogID() string {
	var indexes []string
	p := scenarioProfile(s)
	for _, t := range tables {
		for _, idx := range p.reviewIndexes(t.name) {
			if slices.Contains(s.Tables, t.name) {
				indexes = append(indexes, idx.name+":"+K(t.name, strings.Split(idx.columns, ",")...).String())
			}
		}
		if keys := p.index(t); len(keys) > 0 && slices.Contains(s.Tables, t.name) {
			indexes = append(indexes, K(t.name, keys...).String())
		}
	}
	return strings.Join(append([]string{Catalog, "PRIMARY(id)"}, indexes...), "+")
}

type pair struct {
	n                  int
	claim, control     string
	positive, negative string
	seed               Scenario
	change             func(*Scenario)
}

// Cases returns the independent paired manifest, including optional boundaries.
func Cases() []Scenario {
	orders, events := []string{"orders"}, []string{"events"}
	ordered := OrdersTop + " ORDER BY created_at DESC LIMIT 20"
	stream := OrdersTop + " ORDER BY created_at DESC LIMIT 12"
	ordered2 := OrdersTop + " ORDER BY created_at DESC, amount DESC LIMIT 20"
	strictOrder := K("orders", "tenant_id", "status", "created_at", "amount")
	lookup := "SELECT i.price FROM orders AS o LEFT JOIN order_items AS i ON i.order_id = o.id WHERE o.id = 1"
	both := "SELECT id FROM events WHERE event_type = 'purchase' UNION ALL SELECT id FROM orders WHERE status = 'CANCELLED'"
	same := "SELECT e.id FROM events AS e WHERE e.event_type = 'purchase' UNION ALL SELECT u.id FROM events AS u WHERE "
	pairs := []pair{
		{1, "Top N winner changes with residual pass rate", "profile", "common", "rare",
			Scenario{SQL: PriorityTop, Tables: orders, Keys: []Key{FilterKey, OrderKey}, Component: true, Expect: "ordered index wins"},
			func(s *Scenario) { s.Profile = "priority-rare"; s.Expect = "range index wins" }},
		{2, "OFFSET spends the ordered path's early-stop budget", "offset", "early", "beyond",
			Scenario{SQL: ordered, Tables: orders, Keys: []Key{PrefixKey, OrderKey}, Agent: true, Component: true, Access: "orders", Expect: "20 rows and bounded prefix"},
			func(s *Scenario) { s.SQL = ordered + " OFFSET 100000"; s.Expect = "zero output and full prefix" }},
		{3, "Reverse traversal must supply all ORDER BY directions", "direction", "full", "mixed",
			Scenario{SQL: ordered2, Tables: orders, Keys: []Key{strictOrder}, Agent: true, Component: true, Access: "orders", Expect: "full descending order"},
			func(s *Scenario) {
				s.SQL = strings.Replace(ordered2, "amount DESC", "amount ASC", 1)
				s.Expect = "filesort for the all-ascending fixture index"
			}},
		{4, "Filesort must consume all qualifying input before LIMIT", "order expression", "stream", "blocking",
			Scenario{SQL: stream, Tables: orders, Keys: []Key{PrefixKey, OrderKey}, Agent: true, Component: true, Access: "orders", Expect: "ordered pipeline examines a prefix"},
			func(s *Scenario) {
				s.SQL = strings.Replace(stream, "created_at DESC", "ABS(created_at) DESC", 1)
				s.Expect = "blocking sort consumes whole child"
			}},
		{5, "Identical key shape has different benefit for cold and hot literals", "literal", "cold", "hot",
			Scenario{SQL: EventCold, Tables: events, Keys: []Key{EventKey}, Agent: true, Access: "events", Expect: "recommend event_type for 1% purchase"},
			func(s *Scenario) { s.SQL = EventHot; s.Expect = "do not recommend event_type for 95% view" }},
		{6, "Identical event-type distribution has different benefit at different scale", "profile", "large", "small",
			Scenario{SQL: "SELECT id, event_type FROM events WHERE event_type = 'purchase'", Tables: events, Keys: []Key{EventKey}, Agent: true, Component: true, Access: "events", Expect: "large baseline exposes scale benefit"},
			func(s *Scenario) {
				s.Profile = "small-table"
				s.Expect = "the same 1% is one row and has little absolute benefit"
			}},
		{7, "Sampled joint counts can differ while marginal-only estimate stays the same", "profile", "strong", "weak",
			Scenario{SQL: "SELECT email FROM customers WHERE region = 'NORTH' AND tier = 3", Tables: []string{"customers"}, Keys: []Key{K("customers", "tier", "region")}, Component: true, Expect: "strong association visible in samples, not yet in conjunct cardinality"},
			func(s *Scenario) {
				s.Profile = "weak-correlation"
				s.Expect = "weak association visible in samples; same marginal estimate"
			}},
		{8, "Identical visible statistics do not identify residual hit position", "profile", "front", "back",
			Scenario{SQL: PriorityTop, Profile: "priority-front", Tables: orders, Keys: []Key{FilterKey, OrderKey}, Component: true, Expect: "20th hit at position 20"},
			func(s *Scenario) {
				s.Profile = "priority-back"
				s.Expect = "20th hit at position 75020; estimate cannot see the difference"
			}},
		{9, "Projection controls covering and lookup costs", "projection", "covered", "lookup",
			Scenario{SQL: "SELECT id FROM events WHERE event_type = 'click'", Tables: events, Keys: []Key{EventKey}, Agent: true, Component: true, Access: "events", Expect: "implicit primary key covers id"},
			func(s *Scenario) {
				s.SQL = strings.Replace(s.SQL, "SELECT id", "SELECT payload", 1)
				s.Expect = "payload requires lookup or table scan"
			}},
		{10, "Coverage pays for fewer lookups but wider keys cost more to read", "literal", "sparse", "dense",
			Scenario{SQL: "SELECT customer_id FROM orders WHERE status = 'CANCELLED'", Tables: orders, Keys: []Key{StatusKey, K("orders", "status", "customer_id"), K("orders", "status", "customer_id", "created_at", "tenant_id", "amount")}, Component: true, Expect: "lower lookup work at 1/12, prefer narrow covering"},
			func(s *Scenario) {
				s.SQL = strings.Replace(s.SQL, "CANCELLED", "PAID", 1)
				s.Expect = "more lookup work at 5/6, prefer narrow covering"
			}},
		{11, "Existing equivalent index suppresses duplicate executable action", "catalog", "absent", "present",
			Scenario{SQL: "SELECT * FROM events WHERE event_type = 'click'", Tables: events, Keys: []Key{EventKey}, Agent: true, Component: true, Access: "events", Expect: "emit event_type DDL only when absent"},
			func(s *Scenario) { s.Profile = "existing-event-index"; s.Expect = "existing event_type covers design" }},
		{12, "A serviceable sort suffix can extend an existing filter prefix", "catalog", "prefix", "complete",
			Scenario{SQL: ordered, Profile: "existing-prefix-index", Tables: orders, Keys: []Key{PrefixKey, OrderKey}, Agent: true, Access: "orders", Expect: "only longer ordering design is useful"},
			func(s *Scenario) {
				s.Profile = "existing-order-index"
				s.Expect = "existing full key avoids redundant DDL"
			}},
		{13, "Equality prefix narrows the range; a range-first layout cannot do that", "leading predicate", "bound", "unbound",
			Scenario{SQL: OrdersTop + " AND priority >= 90", Tables: orders, Keys: []Key{FilterKey, K("orders", "priority", "tenant_id", "status")}, Component: true, Expect: "use equality prefix then priority range"},
			func(s *Scenario) {
				s.SQL = strings.Replace(s.SQL, "tenant_id = 1001 AND ", "", 1)
				s.Expect = "range-first layout wins when tenant_id unbound"
			}},
		{14, "OR merge requires a safe access path for every branch", "branch expression", "indexed", "wrapped",
			Scenario{SQL: "SELECT payload FROM events WHERE user_id = 2000 OR event_type = 'purchase'", Tables: events, Keys: []Key{UserKey, EventKey}, Component: true, Expect: "adopt both disjoint access keys when legal"},
			func(s *Scenario) {
				s.SQL = strings.Replace(s.SQL, "event_type =", "COALESCE(event_type, '') =", 1)
				s.Expect = "no unsafe partial union"
			}},
		{15, "Parameterized JOIN cost reflects supported fanout evidence and correct inner binding", "profile", "low", "high",
			Scenario{SQL: lookup, Tables: []string{"orders", "order_items"}, Keys: []Key{OrderItemKey}, Component: true, Expect: "ordinary order lookups target alias i"},
			func(s *Scenario) {
				s.Profile = "high-fanout"
				s.Expect = "lower order_id NDV increases modeled lookup work; exact hotspot is not exposed"
			}},
		{16, "Combination evidence must identify both independently applied and actually used actions", "catalog", "both", "one",
			Scenario{SQL: both, Tables: []string{"orders", "events"}, Keys: []Key{EventKey, StatusKey}, Component: true, Expect: "both branch improvements are adopted"},
			func(s *Scenario) {
				s.Profile = "existing-status-index"
				s.Expect = "only event action adds an adopted design"
			}},
		{17, "Same-table UNION keeps occurrence provenance for distinct and shared designs", "second branch predicate", "distinct", "shared",
			Scenario{SQL: same + "u.user_id = 2000", Tables: events, Keys: []Key{EventKey, UserKey}, Component: true, Expect: "different keys serve separate blocks"},
			func(s *Scenario) {
				s.SQL = same + "u.event_type = 'purchase'"
				s.Expect = "same design once, adopted in two distinct blocks"
			}},
		{18, "Equality with NULL cannot use the same evidence as a non-NULL equality", "literal", "nonnull", "equals-null",
			Scenario{SQL: "SELECT * FROM events WHERE user_id = 2000", Tables: events, Keys: []Key{UserKey}, Agent: true, Access: "events", Expect: "selective non-NULL equality supports user_id"},
			func(s *Scenario) {
				s.SQL = strings.Replace(s.SQL, "2000", "NULL", 1)
				s.Expect = "no executable index action for a never-true predicate"
			}},
		{19, "Unknown row estimate prevents quantification while keeping the proposed key", "row estimate", "available", "missing",
			Scenario{SQL: "SELECT * FROM events WHERE event_type IN ('purchase', 'click')", Tables: events, Keys: []Key{EventKey}, Agent: true, Access: "events", Expect: "whole-query comparison and recommendation"},
			func(s *Scenario) {
				s.Profile = "missing-stats"
				s.Expect = "retain candidate with statistics reason, without a quantified action"
			}},
		{20, "Search preserves finished evidence and distinguishes budget from attempted failure", "budget", "complete", "truncated",
			Scenario{SQL: strings.Replace(both, "purchase", "click", 1), Tables: []string{"orders", "events"}, Keys: []Key{EventKey, StatusKey}, Component: true, Budget: 8, Expect: "finish both independent evaluations and combination"},
			func(s *Scenario) {
				s.Budget = 1
				s.Expect = "first evaluation survives, remaining candidate is unattempted"
			}},
	}
	var out []Scenario
	for _, p := range pairs {
		s := p.seed
		s.Group, s.ID, s.Claim, s.Role, s.Control = p.n, fmt.Sprintf("%02d-%s", p.n, p.positive), p.claim, "positive", p.control
		if s.Profile == "" {
			s.Profile = "priority-common"
		}
		s.Baseline = "unmodified catalog and unmodified SQL for this scenario"
		out = append(out, s)
		n := s
		n.ID, n.Role = fmt.Sprintf("%02d-%s", p.n, p.negative), "negative"
		p.change(&n)
		out = append(out, n)
		switch p.n {
		case 2:
			b := s
			b.ID, b.Role, b.SQL, b.Expect = "02-at-boundary", "boundary", ordered+" OFFSET 99980", "20 output after full scan at exact qualifying boundary"
			out = append(out, b)
		case 18:
			b := s
			b.ID, b.Role, b.SQL, b.Expect = "18-is-null", "boundary", "SELECT * FROM events WHERE user_id IS NULL", "1% NULLs; current generator does not admit IS NULL"
			out = append(out, b)
		case 20:
			b := s
			b.ID, b.Role, b.FailKey, b.Expect = "20-failed", "boundary", true, "attempted evaluation fails; first independent evaluation survives"
			out = append(out, b)
		}
	}
	return out
}

// Select runs preflight on the entire manifest before selecting literal ID
// prefixes for this entry. Unknown or wrong-entry IDs must fail.
func Select(t *testing.T, prefix string, agent bool) []Scenario {
	t.Helper()
	cases := Cases()
	if err := Validate(cases); err != nil {
		t.Fatal(err)
	}
	var selected []Scenario
	for _, s := range append(cases, reviewCases()...) {
		if ((agent && s.Agent) || (!agent && s.Component)) && strings.HasPrefix(s.ID, prefix) {
			selected = append(selected, s)
		}
	}
	if len(selected) == 0 {
		t.Fatalf("INDEX_CASE=%q matched no index-matrix scenarios (Agent=%v)", prefix, agent)
	}
	for _, s := range selected {
		if s.Review != nil {
			validateReview(t, prefix, agent)
			break
		}
	}
	return selected
}

// Validate checks catalog and candidate references, pairing, isolation, and data facts.
func Validate(cases []Scenario) error {
	seen := map[string]bool{}
	inputs := map[string]string{}
	group := map[int][]Scenario{}
	for _, s := range cases {
		if s.Group < 1 || s.Group > 20 || seen[s.ID] || !strings.HasPrefix(s.ID, fmt.Sprintf("%02d-", s.Group)) ||
			s.Claim == "" || s.Control == "" || s.Expect == "" || s.Baseline == "" || len(s.Keys) == 0 || (!s.Agent && !s.Component) {
			return fmt.Errorf("invalid matrix scenario: %+v", s)
		}
		seen[s.ID] = true
		input := fmt.Sprintf("%q:%q:%d:%t", s.SQL, s.Profile, s.Budget, s.FailKey)
		if prev := inputs[input]; prev != "" {
			return fmt.Errorf("%s duplicates the inputs of %s", s.ID, prev)
		}
		inputs[input] = s.ID
		p, ok := profiles[s.Profile]
		if !ok {
			return fmt.Errorf("%s: unknown profile %s", s.ID, s.Profile)
		}
		parsed, err := parser.ParseOneStmt(s.SQL)
		if err != nil {
			return fmt.Errorf("%s: %w", s.ID, err)
		}
		if !strings.HasPrefix(s.SQL, "SELECT ") {
			return fmt.Errorf("%s: only SELECT is allowed", s.ID)
		}
		vt, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(Database).BuildVirtualTable(parser.ConvertTiDBStmtToCustom(parsed))
		if err != nil {
			return fmt.Errorf("%s: %w", s.ID, err)
		}
		refs := map[string]bool{}
		for _, pt := range vt.AllPhysicalTables() {
			refs[pt.RealName.L] = true
		}
		if len(refs) != len(s.Tables) {
			return fmt.Errorf("%s: catalog references %v do not match %v", s.ID, s.Tables, refs)
		}
		for _, name := range s.Tables {
			i := slices.IndexFunc(tables, func(t table) bool { return t.name == name })
			if i < 0 || !refs[name] {
				return fmt.Errorf("%s: invalid table %s", s.ID, name)
			}
			t := tables[i]
			for _, k := range append(slices.Clone(s.Keys), K(t.name, p.index(t)...)) {
				if k.Table != name {
					continue
				}
				for _, c := range k.Columns {
					if !slices.ContainsFunc(t.columns, func(col column) bool { return col.name == c }) {
						return fmt.Errorf("%s: invalid column %s", s.ID, k)
					}
				}
			}
		}
		for _, k := range s.Keys {
			if len(k.Columns) == 0 || !slices.Contains(s.Tables, k.Table) {
				return fmt.Errorf("%s: unbound key %s", s.ID, k)
			}
		}
		group[s.Group] = append(group[s.Group], s)
	}
	if len(group) != 20 || len(cases) < 40 {
		return fmt.Errorf("matrix size: %d groups, %d scenarios", len(group), len(cases))
	}
	agentGroups := 0
	for n := 1; n <= 20; n++ {
		g := group[n]
		if len(g) < 2 || g[0].Role != "positive" || g[1].Role != "negative" || g[0].Agent != g[1].Agent {
			return fmt.Errorf("group %02d: invalid pairing: %v", n, g)
		}
		if g[0].Agent {
			agentGroups++
		}
		a, b := g[0], g[1]
		if a.Claim != b.Claim || a.Control != b.Control || a.Component != b.Component || !reflect.DeepEqual(a.Keys, b.Keys) || !slices.Equal(a.Tables, b.Tables) {
			return fmt.Errorf("group %02d: controls or layout changed", n)
		}
		for _, peer := range g[1:] {
			deltas := 0
			for _, changed := range []bool{a.SQL != peer.SQL, a.Profile != peer.Profile, a.Budget != peer.Budget, a.FailKey != peer.FailKey} {
				if changed {
					deltas++
				}
			}
			if deltas != 1 {
				return fmt.Errorf("%s: expected exactly one input change from %s, got %d", peer.ID, a.ID, deltas)
			}
		}
	}
	if agentGroups < 8 {
		return fmt.Errorf("only %d complete Agent groups", agentGroups)
	}
	return checkFacts()
}

// Provider binds projections and primary keys against the same catalog as Agent.
type Provider struct{ Tables map[string]*db.TableInfo }

func (p Provider) GetTableColumns(_, table string) []string {
	if info := p.Tables[table]; info != nil {
		return info.GetColumnNames()
	}
	return nil
}
func (p Provider) GetPrimaryKeyColumns(_, table string) []string {
	if p.Tables[table] != nil {
		return []string{"id"}
	}
	return nil
}
