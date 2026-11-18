package indexmatrix

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ReviewFacts holds independently counted quantities and their fixture contract.
type ReviewFacts map[string]int64

// Check verifies an exact fixture fact without referring to the model result.
func (f ReviewFacts) check(label string, got, want int64) error {
	f[label] = got
	if got != want {
		return fmt.Errorf("%s: got %d, want %d", label, got, want)
	}
	return nil
}

func reviewRows(s Scenario, name string, consume func([]any)) {
	p := scenarioProfile(s)
	for _, t := range tables {
		if t.name != name {
			continue
		}
		p = p.forReviewTable(t)
		t = reviewTable(t, p)
		for i := int64(0); i < p.rows(t); i++ {
			consume(synthRow(t, p, i))
		}
		return
	}
	panic("unknown review table " + name)
}

func rowID(r []any) int64 { return r[0].(int64) }

type reviewOrder struct {
	id, tenant, customer, when, priority, amount int64
	status                                       string
}

func reviewOrders(s Scenario) []reviewOrder {
	out := make([]reviewOrder, 240001)
	reviewRows(s, "orders", func(r []any) {
		id := rowID(r)
		out[id] = reviewOrder{id, r[1].(int64), r[2].(int64), r[4].(int64), r[5].(int64), r[6].(int64), r[3].(string)}
	})
	return out
}

// CountReviewFacts computes the review facts by filtering, counting and sorting
// generated rows. None of these facts are passed to the recommendation model.
func CountReviewFacts(s Scenario) (ReviewFacts, error) {
	f := ReviewFacts{}
	var err error
	check := func(name string, got, want int64) {
		if e := f.check(name, got, want); err == nil {
			err = e
		}
	}
	part := func(a, b int64) int64 {
		if s.Review.Alternate {
			return b
		}
		return a
	}
	switch s.Review.Group {
	case "J01", "J02", "J03", "J04", "J05", "J06", "J11", "J12":
		reviewJoinFacts(s, f, check, part)
	case "J07", "J08", "J09":
		reviewJoinOrderFacts(s, f, check, part)
	case "J10":
		type key struct{ tenant, user int64 }
		probe, drive := map[key]int64{}, map[key]int64{}
		reviewRows(s, "events", func(r []any) {
			if r[2] != nil && r[4].(int64) >= baseTime {
				k := key{r[1].(int64), r[2].(int64)}
				probe[k]++
				if r[3] == "purchase" {
					drive[k]++
				}
			}
		})
		var rows, purchases int64
		for k, n := range drive {
			rows += n * probe[k]
			purchases += n
		}
		check("driver_matches", purchases, 1000)
		f["output_rows"] = rows
		if rows <= purchases {
			err = fmt.Errorf("self-join lacks repeated matches: %v", f)
		}
	case "SQ01", "SQ02", "SQ03", "SQ04", "SQ09", "SQ10", "SQ11":
		reviewMembershipFacts(s, f, check, part)
	case "SQ05", "SQ06", "SQ07", "SQ08", "SQ12", "SQ13", "SQ14":
		reviewScalarFacts(s, f, check, part)
	case "G01", "G02", "G03", "G04", "G05", "G06", "G07", "G08":
		reviewGroupFacts(s, f, check, part)
	default:
		reviewPredicateFacts(s, f, check, part)
	}
	return f, err
}

func reviewJoinFacts(s Scenario, f ReviewFacts, check func(string, int64, int64), part func(int64, int64) int64) {
	orders := reviewOrders(s)
	tenants := map[int64]int64{}
	reviewRows(s, "customers", func(r []any) {
		if r[2] == "NORTH" {
			tenants[rowID(r)] = r[1].(int64)
		}
	})
	north := int64(len(tenants))
	wantNorth := int64(100)
	if s.Review.Group == "J01" {
		wantNorth = part(1, 5000)
	}
	check("north_customers", north, wantNorth)
	var output, unmatched, matchingOrders int64
	match := map[int64]int64{}
	suffix := make([]int64, 10002)
	for _, o := range orders[1:] {
		suffix[o.customer]++
		if _, ok := tenants[o.customer]; !ok {
			continue
		}
		switch s.Review.Group {
		case "J01":
			if o.status != "CANCELLED" {
				continue
			}
		case "J04":
			check("tenant_link_consistent", o.tenant, tenants[o.customer])
		case "J05":
			if o.status != "PAID" {
				continue
			}
		}
		matchingOrders++
		match[o.customer]++
	}
	switch s.Review.Group {
	case "J01":
		for c := range tenants {
			check("cancelled_orders_per_customer", match[c], 2)
			check("orders_per_customer", suffix[c], 24)
		}
		check("output_rows", matchingOrders, part(2, 10000))
	case "J02":
		var sku int64
		customers, distinctOrders := map[int64]bool{}, map[int64]bool{}
		reviewRows(s, "order_items", func(r []any) {
			if r[2] == int64(42) {
				sku++
				o := orders[r[1].(int64)]
				distinctOrders[o.id], customers[o.customer] = true, true
				if tenants[o.customer] != 0 {
					output++
				}
			}
		})
		check("sku_42_items", sku, part(100, 98000))
		f["matching_orders"], f["matching_customers"], f["output_rows"] = int64(len(distinctOrders)), int64(len(customers)), output
	case "J03":
		events := map[int64]int64{}
		reviewRows(s, "events", func(r []any) {
			if r[2] != nil && r[3] == "purchase" && tenants[r[2].(int64)] == r[1] {
				events[r[2].(int64)]++
			}
		})
		for c := range tenants {
			check("event_fanout", events[c], part(1, 100))
		}
		reviewRows(s, "order_items", func(r []any) {
			output += events[orders[r[1].(int64)].customer]
		})
		check("output_rows", output, part(4800, 480000))
	case "J04":
		check("output_rows", matchingOrders, 2400)
	case "J05", "J06":
		if s.Review.Group == "J06" {
			clear(match)
			matchingOrders = 0
			reviewRows(s, "order_items", func(r []any) {
				c := orders[r[1].(int64)].customer
				if tenants[c] != 0 {
					match[c]++
					matchingOrders++
				}
			})
		}
		unmatched = north - int64(len(match))
		check("unmatched_customers", unmatched, 40)
		output = matchingOrders
		if !s.Review.Alternate {
			output += unmatched
		}
		want := part(1480, 1440)
		if s.Review.Group == "J06" {
			want = part(160, 120)
		}
		check("output_rows", output, want)
	case "J11":
		check("output_rows", part(matchingOrders, north*int64(len(orders)-1)), part(2400, 24000000))
	case "J12":
		for i := len(suffix) - 2; i > 0; i-- {
			suffix[i] += suffix[i+1]
		}
		for c := range tenants {
			output += max(suffix[c+1], 1)
		}
		check("output_rows", part(matchingOrders, output), part(2400, 23878800))
	}
}

func reviewJoinOrderFacts(s Scenario, f ReviewFacts, check func(string, int64, int64), part func(int64, int64) int64) {
	orders := reviewOrders(s)
	var eligible []reviewOrder
	for _, o := range orders[1:] {
		if o.tenant == 1001 && (s.Review.Group == "J09" || o.status == "PAID") {
			eligible = append(eligible, o)
		}
	}
	f["filtered_orders"] = int64(len(eligible))
	switch {
	case s.Review.Group == "J07" && s.ID != "J07-detail-order":
		tiers := map[int64]int64{}
		reviewRows(s, "customers", func(r []any) { tiers[rowID(r)] = r[3].(int64) })
		slices.SortFunc(eligible, func(a, b reviewOrder) int {
			if s.Review.Alternate {
				if d := cmp.Compare(tiers[b.customer], tiers[a.customer]); d != 0 {
					return d
				}
			} else if d := cmp.Compare(b.when, a.when); d != 0 {
				return d
			}
			return cmp.Compare(b.id, a.id)
		})
		check("first_order", eligible[0].id, part(240000, 239999))
		f["twentieth_order"] = eligible[19].id
	case s.Review.Group == "J08":
		fanout := make(map[int64]int64)
		reviewRows(s, "order_items", func(r []any) { fanout[r[1].(int64)]++ })
		var seen, hit int64
		for i := len(eligible) - 1; i >= 0; i-- {
			check("per_order_fanout", fanout[eligible[i].id], part(1, 20))
			if seen < 20 {
				hit++
				seen += fanout[eligible[i].id]
			}
		}
		check("orders_for_twentieth_result", hit, part(20, 1))
	case s.Review.Group == "J09":
		var count, withQuantity int64
		reviewRows(s, "order_items", func(r []any) {
			if r[2] == int64(42) && orders[r[1].(int64)].tenant == 1001 {
				count++
				if r[3].(int64) >= 3 {
					withQuantity++
				}
			}
		})
		check("both_quantity_classes_exist", boolInt(withQuantity > 0 && count > withQuantity), 1)
		f["output_rows"] = part(count, withQuantity)
	default:
		var highestCost int64
		reviewRows(s, "order_items", func(r []any) {
			o := orders[r[1].(int64)]
			if o.tenant == 1001 && o.status == "PAID" {
				highestCost = max(highestCost, r[4].(int64))
			}
		})
		check("max_price", highestCost, 999)
	}
}

func reviewMembershipFacts(s Scenario, f ReviewFacts, check func(string, int64, int64), part func(int64, int64) int64) {
	matches := map[int64]int64{}
	var nulls int64
	switch s.Review.Group {
	case "SQ02", "SQ04":
		reviewRows(s, "events", func(r []any) {
			if r[2] == nil {
				nulls++
			} else if s.Review.Group == "SQ04" || r[3] == "purchase" {
				matches[r[2].(int64)]++
			}
		})
		if s.Review.Group == "SQ02" {
			check("inner_NULL", nulls, part(0, 1000))
			check("output_rows", 10000-int64(len(matches)), 9000)
		} else {
			check("inner_NULL", nulls, part(0, 1))
			check("inner_NDV", int64(len(matches)), 5000)
			output := int64(10000 - len(matches))
			if nulls != 0 {
				output = 0
			}
			check("output_rows", output, part(5000, 0))
		}
	default:
		orders := reviewOrders(s)
		var input int64
		switch s.Review.Group {
		case "SQ01", "SQ03", "SQ11":
			for _, o := range orders[1:] {
				switch s.Review.Group {
				case "SQ01":
					if o.status == "CANCELLED" {
						matches[o.customer]++
					}
				case "SQ03":
					if o.status == "PAID" {
						input++
						matches[o.customer]++
					}
				case "SQ11":
					if o.priority >= 90 && (!s.Review.Alternate || o.tenant == 1001) {
						matches[o.id]++
					}
				}
			}
		case "SQ09", "SQ10":
			found := map[int64]bool{}
			reviewRows(s, "order_items", func(r []any) {
				o := orders[r[1].(int64)]
				if o.status != "PAID" {
					return
				}
				price := r[4].(int64)
				pass := price >= 18 && price <= 33
				if s.Review.Group == "SQ09" {
					pass = r[2] == int64(9001) && o.tenant == 1001
				}
				if pass {
					input++
					found[o.id] = true
					matches[o.customer]++
				}
			})
			check("duplicate_items_for_membership", boolInt(input > int64(len(found)) && len(found) > len(matches)), 1)
			f["matching_orders"], f["matching_items"] = int64(len(found)), input
		}
		switch s.Review.Group {
		case "SQ01":
			var drive, out int64
			reviewRows(s, "customers", func(r []any) {
				if r[1] == int64(1001) {
					drive++
					if matches[rowID(r)] > 0 {
						out++
					}
					check("cancelled_per_customer", matches[rowID(r)], 2)
				}
			})
			check("drivers", drive, part(8000, 10))
			check("output_rows", out, part(8000, 10))
		case "SQ03":
			check("paid_rows", input, 100000)
			check("output_rows", int64(len(matches)), part(10000, 1000))
			for _, n := range matches {
				check("member_frequency", n, part(10, 100))
			}
		case "SQ09":
			check("matching_customers", int64(len(matches)), 1000)
			f["output_rows"] = min(int64(len(matches)), 50)
		case "SQ10":
			f["output_rows"] = int64(len(matches))
		case "SQ11":
			check("output_rows", int64(len(matches)), part(60000, 30000))
		}
	}
}

func reviewScalarFacts(s Scenario, f ReviewFacts, check func(string, int64, int64), part func(int64, int64) int64) {
	orders := reviewOrders(s)
	switch s.Review.Group {
	case "SQ05", "SQ07":
		type aggregate struct{ sum, n int64 }
		key := func(o reviewOrder) int64 {
			if s.Review.Group == "SQ07" {
				return o.customer
			}
			return o.tenant
		}
		byKey := map[int64]aggregate{}
		for _, o := range orders[1:] {
			a := byKey[key(o)]
			byKey[key(o)] = aggregate{a.sum + o.amount, a.n + 1}
		}
		var rows, outside int64
		for _, o := range orders[1:] {
			k := key(o)
			if s.ID == "SQ05-A" {
				k = 1001
			}
			a := byKey[k]
			matches := o.amount*a.n > a.sum
			if s.Review.Group == "SQ07" {
				if matches && o.tenant != 1001 {
					outside++
				}
				if s.Review.Alternate {
					matches = matches || o.tenant == 1001
				} else {
					matches = matches && o.tenant == 1001
				}
			}
			if matches {
				rows++
			}
		}
		check("nontrivial_scalar_result", boolInt(rows > 0 && rows < 240000), 1)
		f["predicate_matches"], f["outside_tenant_scalar_matches"] = rows, outside
		if s.Review.Group == "SQ07" {
			check("OR_extra_members_exist", boolInt(outside > 0), 1)
		}
	case "SQ06", "SQ08":
		var counts, sums = map[int64]int64{}, map[int64]int64{}
		top := map[int64]reviewOrder{}
		for _, o := range orders[1:] {
			counts[o.customer]++
			sums[o.customer] += o.amount
			prev := top[o.customer]
			if o.when > prev.when || o.when == prev.when && (s.Review.Alternate && o.id < prev.id || !s.Review.Alternate && o.id > prev.id) {
				top[o.customer] = o
			}
		}
		var n int64
		reviewRows(s, "customers", func(r []any) {
			if r[1] == int64(1001) {
				id := rowID(r)
				n++
				check("orders_per_customer", counts[id], 24)
				if s.Review.Group == "SQ06" {
					check("amount_sum", sums[id], 300)
				} else {
					check("latest_amount", top[id].amount, (id-1)*24+part(24, 21))
				}
			}
		})
		check("tenant_customers", n, 1000)
		f["output_rows"] = n
		if s.Review.Group == "SQ06" {
			f["output_rows"] = min(n, part(1, 100))
		}
	case "SQ12":
		var producer []reviewOrder
		for _, o := range orders[1:] {
			if o.tenant == 1001 {
				producer = append(producer, o)
			}
		}
		check("producer_rows", int64(len(producer)), 1000)
		if s.Review.Alternate {
			producer = producer[len(producer)-100:]
		}
		var rows int64
		for _, o := range producer {
			if o.priority >= 90 {
				rows++
			}
		}
		check("output_rows", rows, part(100, 0))
	case "SQ13":
		sums := map[int64]int64{}
		for _, o := range orders[1:] {
			if o.status == "PAID" {
				sums[o.customer] += o.amount
			}
		}
		var above, equal int64
		for _, v := range sums {
			if v > 1000 {
				above++
			}
			if v == 1000 {
				equal++
			}
		}
		check("producer_groups", int64(len(sums)), 100)
		check("at_threshold", equal, 34)
		check("output_rows", part(int64(len(sums)), above), part(100, 33))
	case "SQ14":
		var high, low, producer int64
		for _, o := range orders[1:] {
			if o.tenant != 1001 {
				continue
			}
			producer++
			if o.priority >= 90 {
				high++
			}
			if o.priority < 10 {
				low++
			}
		}
		check("producer_rows", producer, 100000)
		check("first_consumer", high, 25000)
		check("second_consumer", low, 10000)
		check("output_rows", part(high, high+low), part(25000, 35000))
	}
}

func reviewGroupFacts(s Scenario, f ReviewFacts, check func(string, int64, int64), part func(int64, int64) int64) {
	switch s.Review.Group {
	case "G06":
		users := map[int64][]int64{}
		reviewRows(s, "events", func(r []any) {
			if r[1] == int64(1001) && r[3] == "purchase" {
				u := r[2].(int64)
				users[u] = append(users[u], rowID(r))
			}
		})
		check("partitions", int64(len(users)), 100)
		var sum int64
		for u := int64(1); u <= 100; u++ {
			ids := users[u]
			check("partition_rows", int64(len(ids)), 10)
			if len(ids) == 0 {
				continue
			}
			// occurred_at is increasing with id. rn=1 sorts first, then user_id.
			if u <= 20 {
				sum += ids[len(ids)-1]
			}
		}
		check("top20_id_sum", sum, 18210)
	case "G07":
		var times []int64
		reviewRows(s, "events", func(r []any) {
			if r[1] == int64(1001) && r[2] == int64(2000) {
				times = append(times, r[4].(int64))
			}
		})
		check("frame_input_rows", int64(len(times)), 3)
		if len(times) != 3 {
			return
		}
		for i, t := range times {
			var rangeSum int64
			for j, peer := range times {
				if peer <= t {
					rangeSum += int64(j + 1)
				}
			}
			check(fmt.Sprintf("range_sum_id_%d", i+1), rangeSum, part([]int64{1, 3, 6}[i], []int64{3, 3, 6}[i]))
		}
	case "G04", "G05":
		seen := map[int64]bool{}
		var paid, pending, paidLast20, pendingLast20 int64
		for _, o := range reviewOrders(s)[1:] {
			if o.status != "PAID" && o.status != "PENDING" {
				continue
			}
			seen[o.customer] = true
			if o.status == "PAID" {
				paid++
				if o.id > 239980 {
					paidLast20++
				}
			} else {
				pending++
				if o.id > 239980 {
					pendingLast20++
				}
			}
		}
		if s.Review.Group == "G04" {
			check("first_branch", paid, 1000)
			check("second_branch", pending, 1000)
			check("output_rows", part(paid+pending, int64(len(seen))), part(2000, 1500))
		} else {
			check("global_paid_count", paidLast20, 10)
			check("global_pending_count", pendingLast20, 10)
			check("output_rows", part(min(paid, 20)+min(pending, 20), min(paid+pending, 20)), part(40, 20))
		}
	default:
		var n, sum, lo, hi int64
		type counts struct {
			n, sum   int64
			values   map[int64]bool
			statuses map[string]bool
		}
		group := map[int64]*counts{}
		for _, o := range reviewOrders(s)[1:] {
			if o.tenant != 1001 {
				continue
			}
			if n == 0 {
				lo, hi = o.amount, o.amount
			}
			n++
			sum += o.amount
			lo = min(lo, o.amount)
			hi = max(hi, o.amount)
			g := group[o.customer]
			if g == nil {
				g = &counts{values: map[int64]bool{}, statuses: map[string]bool{}}
				group[o.customer] = g
			}
			g.n++
			g.sum += o.amount
			g.values[o.amount] = true
			g.statuses[o.status] = true
		}
		switch s.Review.Group {
		case "G01":
			check("groups", int64(len(group)), 1000)
			for _, g := range group {
				check("rows_per_group", g.n, 100)
				check("status_segments_per_group", int64(len(g.statuses)), 2)
			}
		case "G02":
			check("input_rows", n, part(100, 0))
			f["output_rows"] = 1
			if n > 0 {
				check("sum", sum, 5050)
				check("min", lo, 1)
				check("max", hi, 100)
			} else {
				f["NULL_aggregates"] = 3
			}
		case "G03":
			check("input_rows", n, 10000)
			check("output_rows", int64(len(group)), part(10000, 100))
			for _, g := range group {
				check("per_customer_duplicates", g.n, part(1, 100))
			}
		case "G08":
			check("groups", int64(len(group)), 100)
			for _, g := range group {
				var distinct int64
				for v := range g.values {
					distinct += v
				}
				check("sum", part(g.sum, distinct), part(40, 30))
			}
		}
	}
}

func reviewPredicateFacts(s Scenario, f ReviewFacts, check func(string, int64, int64), part func(int64, int64) int64) {
	var n, out, extra int64
	g := s.Review.Group
	switch g {
	case "P04", "P09", "P11", "P13", "P14", "P18":
		seen := map[string]bool{}
		reviewRows(s, "customers", func(r []any) {
			email, _ := r[4].(string)
			switch g {
			case "P04":
				if r[1] == int64(7) && strings.Contains(email, "012") {
					n++
					if strings.HasPrefix(email, "u012") {
						out++
					}
				}
			case "P09":
				if v, e := strconv.Atoi(email); e == nil && v == 123 {
					n++
					if email == "123" {
						out++
					}
				}
			case "P11":
				if r[1] == int64(7) {
					extra++
					if r[4] == nil {
						n++
					} else {
						check("nonnull_unique", boolInt(!seen[email]), 1)
						seen[email] = true
						if email == "u7@example.test" {
							out++
						}
					}
				}
			case "P13":
				if strings.EqualFold(email, "UserA@example.test") {
					n++
					if email == "UserA@example.test" {
						out++
					}
				}
			case "P14":
				if strings.HasPrefix(email, "abcdefgh") {
					n++
					if email == "abcdefgh001@example.test" {
						out++
					}
				}
			case "P18":
				extra = max(extra, int64(len(email)))
				if email == "review@example.test" {
					out++
				}
			}
		})
		switch g {
		case "P04":
			check("output_rows", part(out, n), part(3334, 6667))
		case "P09":
			check("output_rows", part(out, n), part(2500, 7500))
		case "P11":
			check("output_rows", part(out, n), part(1, 624))
			check("bound_tenant_only", extra, 2500)
			if s.ID == "P11-tenant-only" {
				f["output_rows"] = extra
			}
		case "P13":
			check("output_rows", part(n, out), part(6667, 3334))
		case "P14":
			check("full_equality_rows", out, 1)
			check("archived_prefix_collision_bucket", n, 10000)
			f["physical_candidate_matches"] = part(out, n)
		case "P18":
			check("output_rows", out, 1)
			check("short_ASCII_data", boolInt(extra < 1000), 1)
			f["max_encoded_character_bytes"] = part(1000, 4000)
		}
	case "P07":
		reviewRows(s, "events", func(r []any) {
			if r[1] == int64(7) {
				if r[2] == nil {
					n++
				}
				if r[2] == int64(101) {
					out++
				}
			}
		})
		check("output_rows", part(out, n), part(1000, 10000))
	default:
		times := map[int64]int64{}
		var orderRows []reviewOrder
		for _, o := range reviewOrders(s)[1:] {
			if o.tenant != 7 {
				continue
			}
			n++
			matched := false
			switch g {
			case "P01", "P12", "P15":
				matched = o.status == "PAID" || g == "P01" && s.Review.Alternate && o.status == "PENDING"
				if matched {
					times[o.when]++
					orderRows = append(orderRows, o)
				}
			case "P02":
				matched = o.customer == 101 || o.customer == 102
			case "P03":
				matched = o.customer >= 101 && o.customer <= part(103, 104) && o.when >= baseTime
			case "P05":
				a := o.priority >= 0 && o.priority <= 9
				b := o.priority >= part(90, 5) && o.priority <= part(99, 14)
				matched = a || b
				if a && b {
					extra++
				}
			case "P06":
				matched = o.when >= baseTime && o.when < baseTime+part(86400, 0)
				if o.when == baseTime+86400 {
					extra++
				}
			case "P08":
				matched = o.status != "CANCELLED" && !s.Review.Alternate
			case "P10":
				matched = o.when > baseTime || o.when == baseTime && o.id > 500
				if o.when == baseTime {
					extra++
				}
			case "P16":
				orderRows = append(orderRows, o)
			case "P17":
				matched = time.Unix(o.when, 0).UTC().Format(time.DateOnly) == "2026-01-02"
			}
			if matched {
				out++
			}
		}
		f["tenant7_rows"] = n
		f["predicate_matches"] = out
		switch g {
		case "P01", "P12", "P15":
			check("unique_times_in_match", int64(len(times)), out)
			check("predicate_matches", out, 40000*part(1, map[bool]int64{true: 2, false: 1}[g == "P01"]))
			check("has_full_topn", boolInt(len(orderRows) >= 20), 1)
			if g == "P15" {
				f["serving_index_available"] = part(1, 0)
			}
		case "P02":
			check("predicate_matches", out, 30000)
		case "P03":
			check("predicate_matches", out, part(22500, 30000))
		case "P05":
			check("overlap", extra, part(0, 6000))
			check("predicate_matches", out, part(24000, 18000))
		case "P06":
			check("predicate_matches", out, part(48000, 0))
			check("excluded_upper_endpoint", extra, 24000)
		case "P08":
			check("predicate_matches", out, part(80000, 0))
		case "P10":
			check("boundary_mass", extra, part(0, 4))
			check("lexicographic_rows", out, part(240000, 239998))
		case "P16":
			slices.SortFunc(orderRows, func(a, b reviewOrder) int {
				if d := cmp.Compare(b.when, a.when); d != 0 {
					return d
				}
				return cmp.Compare(a.priority, b.priority)
			})
			check("multiple_time_points", boolInt(orderRows[0].when > orderRows[len(orderRows)-1].when), 1)
			var violation bool
			for i := 1; i < len(orderRows); i++ {
				a, b := orderRows[i-1], orderRows[i]
				if a.when == b.when && a.priority < b.priority {
					violation = true
					break
				}
			}
			check("reverse_all_ASC_violates_priority", boolInt(violation), 1)
			f["physical_key_satisfies_order"] = part(1, 0)
		case "P17":
			check("date_predicate_matches", out, 48000)
			reviewRows(s, "orders", func(r []any) {
				if len(r) > 8 {
					check("generated_value_matches", boolInt(r[8] == time.Unix(r[4].(int64), 0).UTC().Format(time.DateOnly)), 1)
				}
			})
		}
	}
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
