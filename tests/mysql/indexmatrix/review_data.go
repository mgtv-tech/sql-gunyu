package indexmatrix

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

type reviewIndex struct {
	table, name, columns string
	unique               bool
}

func reviewProfile(s Scenario) profile {
	r := s.Review
	second := r.Alternate
	p := profile{}
	switch r.Group {
	case "J01", "J02", "J03", "J08", "SQ01", "SQ02", "SQ03", "SQ04", "G02", "G03", "G07", "P10":
		p.review = r.Group
		p.alternate = second
	case "J04", "J05", "J06", "J07", "J09", "J11", "J12", "SQ05", "SQ06", "SQ07", "SQ08", "SQ09", "SQ10",
		"SQ12", "SQ13", "SQ14", "G01", "G04", "G05", "G06", "G08",
		"P01", "P02", "P03", "P04", "P05", "P06", "P07", "P08", "P09", "P11", "P12", "P13", "P14", "P15", "P16", "P17", "P18":
		p.review = r.Group
	}
	if s.ID == "J07-detail-order" {
		p.review = "J07"
	}
	add := func(table, name, cols string, unique bool) {
		p.indexes[p.indexCount] = reviewIndex{table, name, cols, unique}
		p.indexCount++
	}
	switch r.Group {
	case "J10":
		if second {
			add("events", "existing_event_probe", "tenant_id,user_id,occurred_at", false)
		}
	case "SQ01", "SQ06", "SQ08", "SQ09":
		add("customers", "existing_customer_tenant", "tenant_id", false)
		if r.Group == "SQ09" && second {
			add("order_items", "existing_item_order_sku", "order_id,sku_id", false)
		}
	case "G01":
		if second {
			add("orders", "existing_group_interrupted", "tenant_id,status,customer_id", false)
		} else {
			add("orders", "existing_group_contiguous", "tenant_id,customer_id", false)
		}
	case "G06":
		if second {
			add("events", "existing_window_interleaved", "tenant_id,event_type,occurred_at,user_id", false)
		} else {
			add("events", "existing_window_compatible", "tenant_id,event_type,user_id,occurred_at", false)
		}
	case "P11":
		add("customers", "existing_unique_email", "tenant_id,email", true)
	case "P12", "P15":
		add("orders", "idx_tenant_status_created", "tenant_id,status,created_at", false)
		if r.Group == "P12" {
			add("orders", "existing_tenant", "tenant_id", false)
		}
	case "P14":
		add("customers", "existing_email", "email", false)
	case "P16":
		add("orders", "existing_mixed_key", "tenant_id,created_at,priority", false)
	case "P17":
		if !second {
			add("orders", "existing_generated_date", "tenant_id,created_date", false)
		}
	}
	return p
}

func scenarioProfile(s Scenario) profile {
	if s.Review != nil {
		return reviewProfile(s)
	}
	p, ok := profiles[s.Profile]
	if !ok {
		panic("unknown profile " + s.Profile)
	}
	return p
}

func (p profile) reviewIndexes(name string) []reviewIndex {
	var out []reviewIndex
	for _, idx := range p.indexes[:p.indexCount] {
		if idx.table == name {
			out = append(out, idx)
		}
	}
	return out
}

func (p profile) forReviewTable(t table) profile {
	q := profile{review: p.review, alternate: p.alternate}
	switch t.name {
	case "customers":
		switch p.review {
		case "J01", "J02", "J03", "J04", "J05", "J06", "J07", "J11", "J12", "SQ01", "SQ06", "SQ08", "SQ09",
			"P04", "P09", "P11", "P13", "P14", "P18":
		default:
			q.review = ""
		}
		q.alternate = p.alternate && (p.review == "J01" || p.review == "SQ01")
	case "orders":
		switch p.review {
		case "J01", "J02", "J03", "J11", "J12", "SQ01":
			q.review, q.alternate = "balanced-orders", false
		case "J04", "J05", "J06", "J07", "J08", "SQ03", "SQ05", "SQ06", "SQ07", "SQ08", "SQ09", "SQ10", "SQ12", "SQ13", "SQ14",
			"G01", "G02", "G03", "G04", "G05", "G08",
			"P01", "P02", "P03", "P05", "P06", "P08", "P10", "P12", "P15", "P16", "P17":
		default:
			q.review = ""
		}
		if slices.Contains([]string{"P12", "P15", "P01"}, q.review) {
			q.review = "tenant-seven-orders"
		}
	case "order_items":
		switch p.review {
		case "J02", "J03", "J06", "J08", "J09", "SQ09", "SQ10":
		default:
			q.review = ""
		}
	case "events":
		switch p.review {
		case "J03", "SQ02", "SQ04", "G06", "G07", "P07":
		default:
			q.review = ""
		}
	}
	if q.review == "" {
		q.alternate = false
	}
	for _, idx := range p.reviewIndexes(t.name) {
		q.indexes[q.indexCount] = idx
		q.indexCount++
	}
	return q
}

func reviewTable(t table, p profile) table {
	if p.review == "" {
		return t
	}
	t.columns = slices.Clone(t.columns)
	for i, c := range t.columns {
		switch {
		case p.review == "P11" && c.name == "email":
			t.columns[i].nullable = true
		case p.review == "P18" && c.name == "email":
			t.columns[i].chars = 1000
		case (p.review == "P09" || p.review == "P13") && c.name == "email":
			t.columns[i].histogram = true
		case (p.review == "P02" || p.review == "P03") && c.name == "customer_id":
			t.columns[i].histogram = true
		case p.review == "SQ10" && c.name == "price":
			t.columns[i].histogram = true
		case p.review == "J02" && c.name == "sku_id":
			t.columns[i].histogram = true
		case p.review == "P06" && c.name == "created_at":
			t.columns[i].histogram = true
		}
	}
	for _, idx := range p.reviewIndexes(t.name) {
		if idx.name == "existing_generated_date" {
			t.columns = append(t.columns, column{"created_date", "date", 0, false, true})
		}
	}
	return t
}

// reviewRow changes only the fields controlled by the review profiles. The
// caller supplies a fresh base row and reuses the shared statistics generator.
func reviewRow(t table, p profile, i int64, r []any) []any {
	g, b := p.review, p.alternate
	switch t.name {
	case "customers":
		north := int64(100)
		switch g {
		case "J01":
			north = 1
			if b {
				north = 5000
			}
		case "SQ01":
			north = 8000
			if b {
				north = 10
			}
		case "SQ06", "SQ08", "SQ09":
			north = 1000
		}
		switch g {
		case "J01", "J02", "J03", "J04", "J05", "J06", "J11", "J12":
			r[2] = "SOUTH"
			if i < north {
				r[2] = "NORTH"
			}
		case "SQ01", "SQ06", "SQ08", "SQ09":
			r[1] = int64(1002) + i%12
			if i < north {
				r[1] = int64(1001)
			}
		case "J07":
			if i == 0 {
				r[3] = int64(1)
			}
			if i == 1 {
				r[3] = int64(3)
			}
		case "P04":
			suffix := []byte{byte('a' + i/676), byte('a' + i/26%26), byte('a' + i%26)}
			r[1], r[4] = int64(7), fmt.Sprintf("%s%s@example.test", []string{"u012", "x012", "u999"}[i%3], suffix)
		case "P09":
			r[4] = []string{"123", "0123", "00123", "124"}[i%4]
		case "P11":
			r[1] = int64(7) + i%4
			if i == 0 {
				r[4] = "u7@example.test"
			} else if i%16 == 0 {
				r[4] = nil
			}
		case "P13":
			r[4] = []string{"UserA@example.test", "usera@example.test", "Other@example.test"}[i%3]
		case "P14":
			r[4] = fmt.Sprintf("abcdefgh%03d@example.test", i+1)
		case "P18":
			if i == 0 {
				r[4] = "review@example.test"
			}
		}
	case "orders":
		// Use ascending id coordinates for profiles that address specific IDs.
		id := r[0].(int64)
		n := id - 1
		switch g {
		case "balanced-orders", "J04", "SQ06", "SQ08", "SQ09", "SQ10":
			customer, within := n/24+1, n%24
			r[2], r[3], r[6] = customer, "PAID", 1+within
			if within < 2 {
				r[3] = "CANCELLED"
			}
			if g == "J04" {
				r[1] = int64(1001) + (customer-1)%13
			}
			if g == "SQ08" {
				r[4], r[6] = baseTime+within/4*60, id
			}
			if g == "SQ09" {
				r[1] = int64(1002) + (customer-1)%12
				if customer <= 1000 {
					r[1] = int64(1001)
				}
			}
		case "J05":
			r[2], r[3] = int64(101)+n%9900, "PENDING"
			if n < 80*24 {
				r[2] = 21 + n/24
				if n >= 20*24 {
					r[3] = "PAID"
				}
			}
		case "J06":
			r[2] = 101 + n%9900
			if n < 80 {
				r[2] = 21 + n
			}
		case "J07":
			r[4] = baseTime + n/10*60
		case "J08", "SQ12", "G02", "G03":
			r[1] = int64(1002)
			selected := int64(1000)
			switch g {
			case "J08":
				selected = 10000
				r[3], r[4] = "PAID", baseTime+id
			case "SQ12":
				r[5] = int64(10)
				if id <= 100 {
					r[5] = int64(90)
				}
			case "G02":
				selected = 100
				r[6] = id
				if b {
					selected = 0
				}
			case "G03":
				selected = 10000
				r[2] = n%10000 + 1
				if b && id <= selected {
					r[2] = n%100 + 1
				}
			}
			if id <= selected {
				r[1] = int64(1001)
			}
		case "SQ03":
			r[3], r[2] = "PENDING", n%10000+1
			if id <= 100000 {
				r[3] = "PAID"
				if b {
					r[2] = n%1000 + 1
				}
			}
		case "SQ13":
			r[3], r[2], r[6] = "PENDING", n%10000+1, int64(1)
			if id <= 300 {
				r[3], r[2] = "PAID", n/3+1
				r[6] = []int64{100, 333, 500}[r[2].(int64)%3]
				if r[2].(int64)%3 == 1 && n%3 == 0 {
					r[6] = int64(334)
				}
			}
		case "SQ14", "G01":
			r[1] = int64(1002)
			if id <= 100000 {
				r[1] = int64(1001)
				if g == "G01" {
					r[2], r[3] = n/100+1, []string{"PAID", "PENDING"}[n%2]
				} else {
					r[5] = int64(10)
					if id <= 25000 {
						r[5] = int64(90)
					} else if id <= 35000 {
						r[5] = int64(0)
					}
				}
			}
		case "G04", "G05":
			r[3] = "CANCELLED"
			if g == "G04" {
				if id <= 1000 {
					r[2], r[3] = id, "PAID"
				} else if id <= 2000 {
					r[2], r[3] = id-500, "PENDING"
				}
			} else {
				r[3] = []string{"PAID", "PENDING"}[n%2]
			}
		case "G08":
			r[1], r[2], r[6] = int64(1002), n/3%10000+1, []int64{10, 10, 20}[n%3]
			if id <= 300 {
				r[1] = int64(1001)
			}
		case "tenant-seven-orders", "P02", "P03", "P05", "P06", "P08", "P10", "P16", "P17":
			r[1], r[3] = int64(7)+n%2, []string{"PAID", "PENDING", "CANCELLED"}[(n/2)%3]
			switch g {
			case "P02", "P03":
				r[2] = 101 + (n/2)%8
				if g == "P03" {
					r[4] = baseTime - 1 + 2*(n/16%2)
				}
			case "P05":
				r[5] = (n / 2) % 100
			case "P06", "P17":
				r[4] = baseTime + []int64{-1, 0, 1, 86400, 86401}[(n/2)%5]
			case "P10":
				r[1], r[4] = int64(7), baseTime+id
				if b && (id == 400 || id == 500 || id == 501 || id == 600) {
					r[4] = baseTime
				}
			case "P16":
				r[4], r[5] = baseTime+n/20, n%5
			}
			if len(t.columns) > len(r) {
				r = append(r, time.Unix(r[4].(int64), 0).UTC().Format(time.DateOnly))
			}
		}
	case "order_items":
		switch g {
		case "J02":
			r[3] = int64(1 + i%5)
			period := int64(4900)
			if b {
				period = 5
			}
			r[2] = 43 + i%20
			if i%period == 0 {
				r[2] = int64(42)
			}
		case "J03":
			// Base hot order IDs are outside the first 2,400 orders.
		case "J06":
			r[1] = 81 + i%239920
			if i < 120 {
				r[1] = 21 + i/2
			}
		case "J08":
			fanout := int64(1)
			if b {
				fanout = 20
			}
			r[1] = 10001 + i%230000
			if i < 10000*fanout {
				r[1] = 1 + i/fanout
			}
		case "J09":
			r[3] = 1 + i%5
			if i%7 == 0 {
				r[2] = int64(42)
			}
		case "SQ09":
			if i < 480000 && r[1].(int64) <= 24000 && r[1].(int64)%24 >= 3 {
				r[2] = int64(9001)
			} else if r[2] == int64(9001) {
				r[2] = int64(9002)
			}
		case "SQ10":
			r[4] = i/2%50 + 1
		}
	case "events":
		switch g {
		case "J03":
			fanout := int64(1)
			if b {
				fanout = 100
			}
			r[2], r[3] = int64(20000), "view"
			if i < 100*fanout {
				user := i/fanout + 1
				r[1], r[2], r[3] = 1001+(user-1)%13, user, "purchase"
			}
		case "SQ02":
			r[2], r[3] = int64(20000), "view"
			if i < 1000 {
				r[2], r[3] = i+1, "purchase"
			} else if b && i < 2000 {
				r[2] = nil
			}
		case "SQ04":
			r[2] = 1 + i%5000
			if b && i == 0 {
				r[2] = nil
			}
		case "G06", "G07":
			r[1], r[3] = int64(1002), "view"
			if g == "G06" && i < 1000 {
				r[1], r[2], r[3], r[4] = int64(1001), 1+i%100, "purchase", baseTime+i
			}
			if g == "G07" && i < 3 {
				r[1], r[2], r[4] = int64(1001), int64(2000), baseTime+i
				if b {
					r[4] = baseTime + i/2
				}
			}
		case "P07":
			r[1], r[2] = int64(7), int64(102)+i%100
			if i%10 == 0 {
				r[2] = nil
			} else if i%100 == 1 {
				r[2] = int64(101)
			}
		}
	}
	return r
}

func reviewColumnMetadata(s Scenario, m *db.TableColumnMeta) {
	if m.Name == "email" && s.Review.Group == "P13" {
		m.CollationName = "utf8mb4_general_ci"
	}
	if m.Name == "email" && s.ID == "P18-A" {
		m.CharacterSetName, m.CollationName = "latin1", "latin1_bin"
		m.CharacterOctetLength = m.CharacterMaximumLength
	}
	if m.Name == "created_date" {
		m.IsGenerated = "ALWAYS"
		m.Extra = "STORED GENERATED"
		m.GenerationExpression = "date(`created_at`)"
	}
}

func reviewIndexKeys(p profile, table string) [][]string {
	var keys [][]string
	for _, idx := range p.reviewIndexes(table) {
		keys = append(keys, strings.Split(idx.columns, ","))
	}
	return keys
}
