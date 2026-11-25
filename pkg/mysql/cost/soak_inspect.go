//go:build soak

package cost

import (
	"encoding/json"
	"time"
)

// SoakInspect reads shared plan-cache counters without changing storage.
func (c *SharedOptimizationCache) SoakInspect() OptimizationCacheStats { return c.stats() }

// SoakEncodedBytes estimates payload size as serialized bytes, not heap usage.
func (c *SharedOptimizationCache) SoakEncodedBytes() int64 {
	if c == nil {
		return 0
	}
	var n int64
	for _, e := range c.plans.Snapshot(time.Now()).Entries {
		b, err := json.Marshal(e.Value)
		if err == nil {
			n += int64(len(e.Key) + len(b))
		}
	}
	return n
}
