package explain

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDNFClone_OpConditionsDeepCopy(t *testing.T) {
	dnf := &DNFResult{
		Conjuncts: []*Conjunct{NewConjunct()},
	}
	dnf.Conjuncts[0].OpConditions.Append(&OpCondition{
		TableL:     "u",
		RealTableL: "users",
		ColumnL:    "age",
	})

	cloned := dnf.Clone()
	clonedCond := cloned.Conjuncts[0].OpConditions.Get(0)
	clonedCond.TableL = ""
	clonedCond.RealTableL = ""

	originCond := dnf.Conjuncts[0].OpConditions.Get(0)
	assert.Equal(t, "u", originCond.TableL)
	assert.Equal(t, "users", originCond.RealTableL)
}
