package parser

import "testing"

func TestSourceLocationCoordinates(t *testing.T) {
	for _, tc := range []struct {
		sql                      string
		start, end, line, column int
	}{
		{"abc", 0, 1, 1, 1}, {"SELECT\n  a\nFROM t", 9, 10, 2, 3},
	} {
		got := sourceLocation(tc.sql, tc.start, tc.end)
		if got.StartOffset != tc.start || got.EndOffset != tc.end || got.Line != tc.line || got.Column != tc.column {
			t.Fatalf("location=%+v", got)
		}
		end := sourceLocation(tc.sql, tc.end, tc.end)
		if end.Line != tc.line || end.Column != tc.column+1 {
			t.Fatalf("end location=%+v", end)
		}
	}
}
