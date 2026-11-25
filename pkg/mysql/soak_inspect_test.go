//go:build soak

package mysql

import (
	"context"
	"testing"
)

func TestSoakInspectDoesNotInitialize(t *testing.T) {
	a, e := NewAgent(context.Background(), "")
	if e != nil {
		t.Fatal(e)
	}
	s := a.SoakInspect()
	if s.Pool.OpenConnections != 0 || s.Optimization.Entries != 0 || len(s.Tables.Layers) != 0 {
		t.Fatalf("unexpected snapshot: %+v", s)
	}
	if e = a.SoakFlush(); e != nil {
		t.Fatal(e)
	}
	a.Close()
	if a.SoakInspect().Pool.OpenConnections != 0 {
		t.Fatal("closed pool")
	}
}
