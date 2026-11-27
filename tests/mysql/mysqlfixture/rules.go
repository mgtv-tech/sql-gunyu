package mysqlfixture

import (
	"fmt"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/optimizer"
)

// ValidateRules rejects typos before the product's rule selection executes.
func ValidateRules(names []string) error {
	registered := map[string]bool{}
	for _, name := range optimizer.DefaultRegistry().AllRuleNames() {
		registered[name] = true
	}
	seen := map[string]bool{}
	for _, name := range names {
		if !registered[name] || seen[name] {
			return fmt.Errorf("invalid/duplicate rule %q", name)
		}
		seen[name] = true
	}
	return nil
}
