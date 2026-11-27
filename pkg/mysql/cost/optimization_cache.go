package cost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	cachecore "github.com/mgtv-tech/sql-gunyu/internal/cache"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

const OptimizationCacheContextKey = "sql_gunyu.global_cost_optimization_cache"

// OptimizationCacheConfig controls the shared whole-query what-if plan cache.
// PersistencePath is optional. A new cache loads that file when it exists.
// Close discards in-memory entries and deletes the file; Flush writes it.
type OptimizationCacheConfig struct {
	MaxEntries      int
	TTL             time.Duration
	PersistencePath string
}

func DefaultOptimizationCacheConfig() *OptimizationCacheConfig {
	return &OptimizationCacheConfig{MaxEntries: 256, TTL: 30 * time.Minute}
}

// SharedOptimizationCache reuses isolated whole-query plan estimates across
// backends. Persistence and lifecycle remain separate from the storage policy.
type SharedOptimizationCache struct {
	// mu serializes file operations; cache readers/writers never acquire it.
	mu              sync.Mutex
	config          OptimizationCacheConfig
	plans           *cachecore.Cache[*QueryPlanEstimate]
	flushedRevision uint64
}

const persistedOptimizationCacheVersion = 4

type persistedOptimizationCacheHeader struct {
	Version int             `json:"version"`
	Entries json.RawMessage `json:"entries"`
}

type persistedOptimizationCache struct {
	Version int                               `json:"version"`
	Entries []persistedOptimizationCacheEntry `json:"entries"`
}

type persistedOptimizationCacheEntry struct {
	Key       string             `json:"key"`
	ExpiresAt time.Time          `json:"expires_at"`
	Plan      *QueryPlanEstimate `json:"plan"`
}

type persistedIndexRef struct {
	Relation relation.Key `json:"relation,omitempty"`
	Table    string       `json:"table"`
	Name     string       `json:"name"`
}

type persistedDetailWire struct {
	Type  string `json:"t"`
	Value any    `json:"v"`
}

type persistedDetailRawWire struct {
	Type  string          `json:"t"`
	Value json.RawMessage `json:"v"`
}

// persistedDetailValue preserves exact Go scalar, slice, and map types across
// JSON persistence so reloaded PlanNode.Details match in-memory plans.
type persistedDetailValue struct {
	Type  string
	Value any
}

func (v persistedDetailValue) MarshalJSON() ([]byte, error) {
	return json.Marshal(persistedDetailWire{Type: v.Type, Value: v.Value})
}

func (v *persistedDetailValue) UnmarshalJSON(data []byte) error {
	var wire persistedDetailRawWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	decoded, err := decodePersistedDetailValue(wire.Type, wire.Value)
	if err != nil {
		return err
	}
	v.Type = wire.Type
	v.Value = decoded
	return nil
}

func isJSONNull(raw json.RawMessage) bool {
	return len(raw) == 0 || strings.TrimSpace(string(raw)) == "null"
}

func toPersistedDetails(details map[string]any) map[string]persistedDetailValue {
	if details == nil {
		return nil
	}
	out := make(map[string]persistedDetailValue, len(details))
	for key, value := range details {
		out[key] = toPersistedDetailValue(value)
	}
	return out
}

func fromPersistedDetails(details map[string]persistedDetailValue) map[string]any {
	if details == nil {
		return nil
	}
	out := make(map[string]any, len(details))
	for key, value := range details {
		out[key] = value.Value
	}
	return out
}

func toPersistedDetailValue(value any) persistedDetailValue {
	switch v := value.(type) {
	case nil:
		return persistedDetailValue{Type: "nil"}
	case bool:
		return persistedDetailValue{Type: "bool", Value: v}
	case string:
		return persistedDetailValue{Type: "string", Value: v}
	case int:
		return persistedDetailValue{Type: "int", Value: strconv.FormatInt(int64(v), 10)}
	case int8:
		return persistedDetailValue{Type: "int8", Value: strconv.FormatInt(int64(v), 10)}
	case int16:
		return persistedDetailValue{Type: "int16", Value: strconv.FormatInt(int64(v), 10)}
	case int32:
		return persistedDetailValue{Type: "int32", Value: strconv.FormatInt(int64(v), 10)}
	case int64:
		return persistedDetailValue{Type: "int64", Value: strconv.FormatInt(v, 10)}
	case uint:
		return persistedDetailValue{Type: "uint", Value: strconv.FormatUint(uint64(v), 10)}
	case uint8:
		return persistedDetailValue{Type: "uint8", Value: strconv.FormatUint(uint64(v), 10)}
	case uint16:
		return persistedDetailValue{Type: "uint16", Value: strconv.FormatUint(uint64(v), 10)}
	case uint32:
		return persistedDetailValue{Type: "uint32", Value: strconv.FormatUint(uint64(v), 10)}
	case uint64:
		return persistedDetailValue{Type: "uint64", Value: strconv.FormatUint(v, 10)}
	case float32:
		return persistedDetailValue{Type: "float32", Value: v}
	case float64:
		return persistedDetailValue{Type: "float64", Value: v}
	case []string:
		return persistedDetailValue{Type: "[]string", Value: v}
	case []bool:
		return persistedDetailValue{Type: "[]bool", Value: v}
	case []int:
		if v == nil {
			return persistedDetailValue{Type: "[]int", Value: []string(nil)}
		}
		encoded := make([]string, len(v))
		for i, item := range v {
			encoded[i] = strconv.FormatInt(int64(item), 10)
		}
		return persistedDetailValue{Type: "[]int", Value: encoded}
	case []int64:
		if v == nil {
			return persistedDetailValue{Type: "[]int64", Value: []string(nil)}
		}
		encoded := make([]string, len(v))
		for i, item := range v {
			encoded[i] = strconv.FormatInt(item, 10)
		}
		return persistedDetailValue{Type: "[]int64", Value: encoded}
	case []uint64:
		if v == nil {
			return persistedDetailValue{Type: "[]uint64", Value: []string(nil)}
		}
		encoded := make([]string, len(v))
		for i, item := range v {
			encoded[i] = strconv.FormatUint(item, 10)
		}
		return persistedDetailValue{Type: "[]uint64", Value: encoded}
	case []float64:
		return persistedDetailValue{Type: "[]float64", Value: v}
	case []any:
		if v == nil {
			return persistedDetailValue{Type: "[]any", Value: []persistedDetailValue(nil)}
		}
		encoded := make([]persistedDetailValue, len(v))
		for i, item := range v {
			encoded[i] = toPersistedDetailValue(item)
		}
		return persistedDetailValue{Type: "[]any", Value: encoded}
	case map[string]any:
		return persistedDetailValue{Type: "map[string]any", Value: toPersistedDetails(v)}
	case map[string]string:
		return persistedDetailValue{Type: "map[string]string", Value: v}
	case map[string]bool:
		return persistedDetailValue{Type: "map[string]bool", Value: v}
	default:
		return persistedDetailValue{Type: "json", Value: v}
	}
}

func decodePersistedDetailValue(kind string, raw json.RawMessage) (any, error) {
	switch kind {
	case "nil":
		return nil, nil
	case "bool":
		var out bool
		return out, json.Unmarshal(raw, &out)
	case "string":
		var out string
		return out, json.Unmarshal(raw, &out)
	case "int":
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		n, err := strconv.ParseInt(s, 10, 0)
		return int(n), err
	case "int8":
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		n, err := strconv.ParseInt(s, 10, 8)
		return int8(n), err
	case "int16":
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		n, err := strconv.ParseInt(s, 10, 16)
		return int16(n), err
	case "int32":
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		n, err := strconv.ParseInt(s, 10, 32)
		return int32(n), err
	case "int64":
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		return strconv.ParseInt(s, 10, 64)
	case "uint":
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		n, err := strconv.ParseUint(s, 10, 0)
		return uint(n), err
	case "uint8":
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		n, err := strconv.ParseUint(s, 10, 8)
		return uint8(n), err
	case "uint16":
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		n, err := strconv.ParseUint(s, 10, 16)
		return uint16(n), err
	case "uint32":
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		n, err := strconv.ParseUint(s, 10, 32)
		return uint32(n), err
	case "uint64":
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		return strconv.ParseUint(s, 10, 64)
	case "float32":
		var out float32
		return out, json.Unmarshal(raw, &out)
	case "float64":
		var out float64
		return out, json.Unmarshal(raw, &out)
	case "[]string":
		if isJSONNull(raw) {
			return []string(nil), nil
		}
		var out []string
		return out, json.Unmarshal(raw, &out)
	case "[]bool":
		if isJSONNull(raw) {
			return []bool(nil), nil
		}
		var out []bool
		return out, json.Unmarshal(raw, &out)
	case "[]int":
		if isJSONNull(raw) {
			return []int(nil), nil
		}
		var encoded []string
		if err := json.Unmarshal(raw, &encoded); err != nil {
			return nil, err
		}
		out := make([]int, len(encoded))
		for i, item := range encoded {
			n, err := strconv.ParseInt(item, 10, 0)
			if err != nil {
				return nil, err
			}
			out[i] = int(n)
		}
		return out, nil
	case "[]int64":
		if isJSONNull(raw) {
			return []int64(nil), nil
		}
		var encoded []string
		if err := json.Unmarshal(raw, &encoded); err != nil {
			return nil, err
		}
		out := make([]int64, len(encoded))
		for i, item := range encoded {
			n, err := strconv.ParseInt(item, 10, 64)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	case "[]uint64":
		if isJSONNull(raw) {
			return []uint64(nil), nil
		}
		var encoded []string
		if err := json.Unmarshal(raw, &encoded); err != nil {
			return nil, err
		}
		out := make([]uint64, len(encoded))
		for i, item := range encoded {
			n, err := strconv.ParseUint(item, 10, 64)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	case "[]float64":
		if isJSONNull(raw) {
			return []float64(nil), nil
		}
		var out []float64
		return out, json.Unmarshal(raw, &out)
	case "[]any":
		if isJSONNull(raw) {
			return []any(nil), nil
		}
		var encoded []persistedDetailValue
		if err := json.Unmarshal(raw, &encoded); err != nil {
			return nil, err
		}
		out := make([]any, len(encoded))
		for i, item := range encoded {
			out[i] = item.Value
		}
		return out, nil
	case "map[string]any":
		if isJSONNull(raw) {
			return map[string]any(nil), nil
		}
		var encoded map[string]persistedDetailValue
		if err := json.Unmarshal(raw, &encoded); err != nil {
			return nil, err
		}
		return fromPersistedDetails(encoded), nil
	case "map[string]string":
		if isJSONNull(raw) {
			return map[string]string(nil), nil
		}
		var out map[string]string
		return out, json.Unmarshal(raw, &out)
	case "map[string]bool":
		if isJSONNull(raw) {
			return map[string]bool(nil), nil
		}
		var out map[string]bool
		return out, json.Unmarshal(raw, &out)
	case "json":
		if isJSONNull(raw) {
			return nil, nil
		}
		var out any
		return out, json.Unmarshal(raw, &out)
	default:
		return nil, fmt.Errorf("unsupported persisted detail type %q", kind)
	}
}

type persistedPlanNode struct {
	Operator     PlanOperator                    `json:"Operator"`
	Children     []*persistedPlanNode            `json:"Children"`
	StartupCost  float64                         `json:"StartupCost"`
	RunCost      float64                         `json:"RunCost"`
	TotalCost    float64                         `json:"TotalCost"`
	OutputRows   int64                           `json:"OutputRows"`
	CostRows     int64                           `json:"CostRows"`
	RowsExamined int64                           `json:"RowsExamined"`
	RowWidth     int64                           `json:"RowWidth"`
	Properties   PhysicalProperties              `json:"Properties"`
	UsedIndexes  []persistedIndexRef             `json:"UsedIndexes"`
	Details      map[string]persistedDetailValue `json:"Details"`
	Pipeline     bool                            `json:"Pipeline"`
}

type persistedQueryPlanEstimate struct {
	UnsupportedScope bool                `json:"unsupported_scope,omitempty"`
	SearchTruncated  bool                `json:"search_truncated,omitempty"`
	Valid            bool                `json:"Valid"`
	StartupCost      float64             `json:"StartupCost"`
	TotalCost        float64             `json:"TotalCost"`
	OutputRows       int64               `json:"OutputRows"`
	RowsExamined     int64               `json:"RowsExamined"`
	Root             *persistedPlanNode  `json:"Root"`
	PlanDigest       string              `json:"PlanDigest"`
	UsedIndexes      []persistedIndexRef `json:"UsedIndexes"`
	Confidence       float64             `json:"Confidence"`
	Warnings         []string            `json:"Warnings"`
	Unsupported      []string            `json:"Unsupported"`
}

type persistedOptimizationCacheEntryWire struct {
	Key       string                      `json:"key"`
	ExpiresAt time.Time                   `json:"expires_at"`
	Plan      *persistedQueryPlanEstimate `json:"plan"`
}

func (e persistedOptimizationCacheEntry) MarshalJSON() ([]byte, error) {
	return json.Marshal(persistedOptimizationCacheEntryWire{
		Key:       e.Key,
		ExpiresAt: e.ExpiresAt,
		Plan:      toPersistedQueryPlanEstimate(e.Plan),
	})
}

func (e *persistedOptimizationCacheEntry) UnmarshalJSON(data []byte) error {
	var wire persistedOptimizationCacheEntryWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	e.Key = wire.Key
	e.ExpiresAt = wire.ExpiresAt
	e.Plan = fromPersistedQueryPlanEstimate(wire.Plan)
	return nil
}

func toPersistedIndexRefs(refs []IndexRef) []persistedIndexRef {
	if refs == nil {
		return nil
	}
	out := make([]persistedIndexRef, len(refs))
	for i, ref := range refs {
		out[i] = persistedIndexRef{Relation: ref.Relation, Table: ref.Table, Name: ref.Name}
	}
	return out
}

func fromPersistedIndexRefs(refs []persistedIndexRef) []IndexRef {
	if refs == nil {
		return nil
	}
	out := make([]IndexRef, len(refs))
	for i, ref := range refs {
		out[i] = IndexRef{Relation: ref.Relation, Table: ref.Table, Name: ref.Name}
	}
	return out
}

func toPersistedPlanNode(node *PlanNode) *persistedPlanNode {
	if node == nil {
		return nil
	}
	var children []*persistedPlanNode
	if node.Children != nil {
		children = make([]*persistedPlanNode, len(node.Children))
		for i, child := range node.Children {
			children[i] = toPersistedPlanNode(child)
		}
	}
	return &persistedPlanNode{
		Operator:     node.Operator,
		Children:     children,
		StartupCost:  node.StartupCost,
		RunCost:      node.RunCost,
		TotalCost:    node.TotalCost,
		OutputRows:   node.OutputRows,
		CostRows:     node.CostRows,
		RowsExamined: node.RowsExamined,
		RowWidth:     node.RowWidth,
		Properties:   node.Properties,
		UsedIndexes:  toPersistedIndexRefs(node.UsedIndexes),
		Details:      toPersistedDetails(node.Details),
		Pipeline:     node.Pipeline,
	}
}

func fromPersistedPlanNode(node *persistedPlanNode) *PlanNode {
	if node == nil {
		return nil
	}
	var children []*PlanNode
	if node.Children != nil {
		children = make([]*PlanNode, len(node.Children))
		for i, child := range node.Children {
			children[i] = fromPersistedPlanNode(child)
		}
	}
	return &PlanNode{
		Operator:     node.Operator,
		Children:     children,
		StartupCost:  node.StartupCost,
		RunCost:      node.RunCost,
		TotalCost:    node.TotalCost,
		OutputRows:   node.OutputRows,
		CostRows:     node.CostRows,
		RowsExamined: node.RowsExamined,
		RowWidth:     node.RowWidth,
		Properties:   node.Properties,
		UsedIndexes:  fromPersistedIndexRefs(node.UsedIndexes),
		Details:      fromPersistedDetails(node.Details),
		Pipeline:     node.Pipeline,
	}
}

func toPersistedQueryPlanEstimate(plan *QueryPlanEstimate) *persistedQueryPlanEstimate {
	if plan == nil {
		return nil
	}
	return &persistedQueryPlanEstimate{
		UnsupportedScope: plan.UnsupportedScope,
		SearchTruncated:  plan.SearchTruncated,
		Valid:            plan.Valid,
		StartupCost:      plan.StartupCost,
		TotalCost:        plan.TotalCost,
		OutputRows:       plan.OutputRows,
		RowsExamined:     plan.RowsExamined,
		Root:             toPersistedPlanNode(plan.Root),
		PlanDigest:       plan.PlanDigest,
		UsedIndexes:      toPersistedIndexRefs(plan.UsedIndexes),
		Confidence:       plan.Confidence,
		Warnings:         plan.Warnings,
		Unsupported:      plan.Unsupported,
	}
}

func fromPersistedQueryPlanEstimate(plan *persistedQueryPlanEstimate) *QueryPlanEstimate {
	if plan == nil {
		return nil
	}
	return &QueryPlanEstimate{
		UnsupportedScope: plan.UnsupportedScope,
		SearchTruncated:  plan.SearchTruncated,
		Valid:            plan.Valid,
		StartupCost:      plan.StartupCost,
		TotalCost:        plan.TotalCost,
		OutputRows:       plan.OutputRows,
		RowsExamined:     plan.RowsExamined,
		Root:             fromPersistedPlanNode(plan.Root),
		PlanDigest:       plan.PlanDigest,
		UsedIndexes:      fromPersistedIndexRefs(plan.UsedIndexes),
		Confidence:       plan.Confidence,
		Warnings:         plan.Warnings,
		Unsupported:      plan.Unsupported,
	}
}

func NewSharedOptimizationCache(config *OptimizationCacheConfig) (*SharedOptimizationCache, error) {
	if config == nil {
		config = DefaultOptimizationCacheConfig()
	}
	resolved := *config
	if resolved.MaxEntries <= 0 {
		resolved.MaxEntries = DefaultOptimizationCacheConfig().MaxEntries
	}
	if resolved.TTL <= 0 {
		resolved.TTL = DefaultOptimizationCacheConfig().TTL
	}
	cache := &SharedOptimizationCache{
		config: resolved,
		plans: cachecore.New(cachecore.Config[*QueryPlanEstimate]{
			MaxEntries: resolved.MaxEntries, TTL: resolved.TTL,
		}),
	}
	if err := cache.load(); err != nil {
		return nil, err
	}
	return cache, nil
}

func (c *SharedOptimizationCache) get(key string) (*QueryPlanEstimate, bool) {
	if c == nil || key == "" {
		return nil, false
	}
	plan, ok := c.plans.Get(key, time.Now())
	if !ok {
		return nil, false
	}
	return cloneQueryPlanEstimate(plan), true
}

func (c *SharedOptimizationCache) put(key string, plan *QueryPlanEstimate) {
	if c == nil || key == "" || plan == nil {
		return
	}
	// Stored plans are immutable, so copying does not hold the storage lock.
	c.plans.Set(key, cloneQueryPlanEstimate(plan), time.Now())
}

func (c *SharedOptimizationCache) stats() OptimizationCacheStats {
	if c == nil {
		return OptimizationCacheStats{}
	}
	stats := c.plans.Stats()
	return OptimizationCacheStats{Hits: stats.Hits, Misses: stats.Misses, Entries: stats.Entries}
}

func (c *SharedOptimizationCache) load() error {
	if c == nil || c.config.PersistencePath == "" {
		return nil
	}
	data, err := os.ReadFile(c.config.PersistencePath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read optimization cache: %w", err)
	}
	var header persistedOptimizationCacheHeader
	if err := json.Unmarshal(data, &header); err != nil {
		return fmt.Errorf("decode optimization cache: %w", err)
	}
	if header.Version != persistedOptimizationCacheVersion {
		return nil
	}
	var persistedEntries []persistedOptimizationCacheEntry
	if !isJSONNull(header.Entries) {
		if err := json.Unmarshal(header.Entries, &persistedEntries); err != nil {
			return fmt.Errorf("decode optimization cache: %w", err)
		}
	}
	now := time.Now()
	entries := make([]cachecore.Entry[*QueryPlanEstimate], 0)
	for _, item := range persistedEntries {
		if item.Key == "" || item.Plan == nil || now.After(item.ExpiresAt) {
			continue
		}
		entries = append(entries, cachecore.Entry[*QueryPlanEstimate]{Key: item.Key, Value: item.Plan, ExpiresAt: item.ExpiresAt})
		if len(entries) >= c.config.MaxEntries {
			break
		}
	}
	c.plans.Restore(entries, now)
	c.flushedRevision = c.plans.Stats().Revision
	return nil
}

// Flush persists a snapshot without holding the plan storage lock during file
// I/O. Updates made after the snapshot remain pending for the next Flush.
func (c *SharedOptimizationCache) Flush() error {
	if c == nil || c.config.PersistencePath == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.plans.Stats().Revision == c.flushedRevision {
		return nil
	}
	snapshot := c.plans.Snapshot(time.Now())
	persisted := persistedOptimizationCache{Version: persistedOptimizationCacheVersion}
	for _, entry := range snapshot.Entries {
		persisted.Entries = append(persisted.Entries, persistedOptimizationCacheEntry{
			Key: entry.Key, ExpiresAt: entry.ExpiresAt, Plan: entry.Value,
		})
	}
	data, err := json.Marshal(persisted)
	if err != nil {
		return fmt.Errorf("encode optimization cache: %w", err)
	}
	directory := filepath.Dir(c.config.PersistencePath)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create optimization cache directory: %w", err)
	}
	temporary, err := os.CreateTemp(directory, ".global-cost-cache-*")
	if err != nil {
		return fmt.Errorf("create optimization cache temp file: %w", err)
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return fmt.Errorf("write optimization cache: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryName, c.config.PersistencePath); err != nil {
		return fmt.Errorf("replace optimization cache: %w", err)
	}
	// Writes made after the snapshot retain a newer revision and are flushed
	// next time. File I/O never blocks plan lookups or inserts.
	c.flushedRevision = snapshot.Revision
	return nil
}

// Close drops every in-memory plan and deletes PersistencePath when it is set.
// It deletes the file even after an explicit Flush, so another cache must load
// it before Close. A missing file is not an error, and Close is idempotent.
func (c *SharedOptimizationCache) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flushedRevision = c.plans.Clear()
	path := c.config.PersistencePath
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove optimization cache: %w", err)
	}
	return nil
}

type OptimizationCacheStats struct {
	Hits               int64
	Misses             int64
	Entries            int
	PlanHits           int64
	PlanMisses         int64
	PlanEntries        int
	AccessPathHits     int64
	AccessPathMisses   int64
	AccessPathEntries  int
	CardinalityHits    int64
	CardinalityMisses  int64
	CardinalityEntries int
}

type joinAccessPathCache struct {
	mu      sync.RWMutex
	entries map[string]*joinMemoEntry
	hits    atomic.Int64
	misses  atomic.Int64
}

type joinCardinalityMemo struct {
	rows       map[int]int64
	confidence float64
	warnings   []string
}

type joinCardinalityCache struct {
	mu      sync.RWMutex
	entries map[string]joinCardinalityMemo
	hits    atomic.Int64
	misses  atomic.Int64
}

type optimizationPlanCache struct {
	mu     sync.RWMutex
	plans  map[string]*QueryPlanEstimate
	hits   atomic.Int64
	misses atomic.Int64
	shared *SharedOptimizationCache
}

func newOptimizationPlanCache() *optimizationPlanCache {
	return &optimizationPlanCache{plans: make(map[string]*QueryPlanEstimate)}
}

func newOptimizationPlanCacheWithShared(shared *SharedOptimizationCache) *optimizationPlanCache {
	return &optimizationPlanCache{plans: make(map[string]*QueryPlanEstimate), shared: shared}
}

func newJoinAccessPathCache() *joinAccessPathCache {
	return &joinAccessPathCache{entries: make(map[string]*joinMemoEntry)}
}

func newJoinCardinalityCache() *joinCardinalityCache {
	return &joinCardinalityCache{entries: make(map[string]joinCardinalityMemo)}
}

func (c *optimizationPlanCache) get(key string) (*QueryPlanEstimate, bool) {
	if c == nil || key == "" {
		return nil, false
	}
	if c.shared != nil {
		return c.shared.get(key)
	}
	c.mu.RLock()
	plan := c.plans[key]
	c.mu.RUnlock()
	if plan == nil {
		c.misses.Add(1)
		return nil, false
	}
	c.hits.Add(1)
	return cloneQueryPlanEstimate(plan), true
}

func (c *optimizationPlanCache) put(key string, plan *QueryPlanEstimate) {
	if c == nil || key == "" || plan == nil {
		return
	}
	if c.shared != nil {
		c.shared.put(key, plan)
		return
	}
	c.mu.Lock()
	c.plans[key] = cloneQueryPlanEstimate(plan)
	c.mu.Unlock()
}

func (c *optimizationPlanCache) stats() OptimizationCacheStats {
	if c == nil {
		return OptimizationCacheStats{}
	}
	if c.shared != nil {
		return c.shared.stats()
	}
	c.mu.RLock()
	entries := len(c.plans)
	c.mu.RUnlock()
	return OptimizationCacheStats{Hits: c.hits.Load(), Misses: c.misses.Load(), Entries: entries}
}

func (b *InternalWhatIfBackend) CacheStats() OptimizationCacheStats {
	if b == nil {
		return OptimizationCacheStats{}
	}
	plan := b.planCache.stats()
	stats := OptimizationCacheStats{
		PlanHits: plan.Hits, PlanMisses: plan.Misses, PlanEntries: plan.Entries,
	}
	if b.accessCache != nil {
		b.accessCache.mu.RLock()
		entries := len(b.accessCache.entries)
		b.accessCache.mu.RUnlock()
		stats.AccessPathHits, stats.AccessPathMisses, stats.AccessPathEntries =
			b.accessCache.hits.Load(), b.accessCache.misses.Load(), entries
	}
	if b.cardinalityCache != nil {
		b.cardinalityCache.mu.RLock()
		entries := len(b.cardinalityCache.entries)
		b.cardinalityCache.mu.RUnlock()
		stats.CardinalityHits, stats.CardinalityMisses, stats.CardinalityEntries =
			b.cardinalityCache.hits.Load(), b.cardinalityCache.misses.Load(), entries
	}
	stats.Hits = stats.PlanHits + stats.AccessPathHits + stats.CardinalityHits
	stats.Misses = stats.PlanMisses + stats.AccessPathMisses + stats.CardinalityMisses
	stats.Entries = stats.PlanEntries + stats.AccessPathEntries + stats.CardinalityEntries
	return stats
}

func (b *InternalWhatIfBackend) CacheVersion() string {
	if b == nil {
		return ""
	}
	parts := AnalysisTableStatsVersion(b.DBCtx, b.TableInfos) + "|" + costModelFingerprint(NewCostContext(b.DBCtx).Cost)
	sum := sha256.Sum256([]byte(parts))
	return hex.EncodeToString(sum[:8])
}

func TableStatsVersion(tableInfos map[relation.Key]*db.TableInfo) string {
	return composeStatsFingerprint(nil, tableInfos)
}

// AnalysisTableStatsVersion returns the public statistics identity, reusing
// precomputed per-table fingerprints for registered immutable snapshots.
func AnalysisTableStatsVersion(ctx *db.DBContext, infos map[relation.Key]*db.TableInfo) string {
	stats := composeStatsFingerprint(ctx, infos)
	if stats == "" {
		return ""
	}
	if id := orderedProbeIdentity(ctx); id != "" {
		sum := sha256.Sum256([]byte(stats + "|ordered-probe=" + id))
		return hex.EncodeToString(sum[:8])
	}
	return stats
}

func analysisStatsFingerprint(ctx *db.DBContext, infos map[relation.Key]*db.TableInfo, _ bool) string {
	return composeStatsFingerprint(ctx, infos)
}

// The plan cache and each calibrated operator validate the same immutable
// inputs during a call. Unregistered replay snapshots can contain many pages.
func (b *InternalWhatIfBackend) planningSnapshot(wholeQuery bool) string {
	if wholeQuery && b.probeSnapshot != "" {
		return b.probeSnapshot
	}
	if b.immutableSnapshots && b.snapshotMemo != nil {
		b.snapshotMemo.mu.RLock()
		if b.snapshotMemo.fullFPSet {
			fp := b.snapshotMemo.fullFP
			b.snapshotMemo.mu.RUnlock()
			return fp
		}
		b.snapshotMemo.mu.RUnlock()

		fp := composeStatsFingerprint(b.DBCtx, b.TableInfos)
		if fp == "" && b.DBCtx != nil && b.DBCtx.Context != nil && b.DBCtx.Context.Err() != nil {
			return ""
		}
		b.snapshotMemo.mu.Lock()
		b.snapshotMemo.fullFP = fp
		b.snapshotMemo.fullFPSet = true
		b.snapshotMemo.mu.Unlock()
		return fp
	}
	return composeStatsFingerprint(b.DBCtx, b.TableInfos)
}

func (b *InternalWhatIfBackend) singleTableStatsFingerprint(tableKey relation.Key, info *db.TableInfo) string {
	if b.immutableSnapshots && b.snapshotMemo != nil && b.TableInfos[tableKey] == info {
		b.snapshotMemo.mu.RLock()
		fp, ok := b.snapshotMemo.singleTable[tableKey]
		b.snapshotMemo.mu.RUnlock()
		if ok {
			return fp
		}
		fp = composeStatsFingerprint(b.DBCtx, map[relation.Key]*db.TableInfo{tableKey: info})
		if fp == "" && b.DBCtx != nil && b.DBCtx.Context != nil && b.DBCtx.Context.Err() != nil {
			return ""
		}
		b.snapshotMemo.mu.Lock()
		if b.snapshotMemo.singleTable == nil {
			b.snapshotMemo.singleTable = make(map[relation.Key]string)
		}
		b.snapshotMemo.singleTable[tableKey] = fp
		b.snapshotMemo.mu.Unlock()
		return fp
	}
	return composeStatsFingerprint(b.DBCtx, map[relation.Key]*db.TableInfo{tableKey: info})
}

func (b *InternalWhatIfBackend) optimizationCacheKey(query *LogicalQuery, design *PhysicalDesign,
	options OptimizeOptions) string {
	// Nested SELECTs may have no source text. The legacy query fingerprint
	// cannot distinguish their complete semantics, so never cache a partial key.
	if !hasQueryCacheIdentity(query) {
		return ""
	}
	stats := b.planningSnapshot(options.WholeQueryCost)
	if stats == "" {
		return ""
	}
	semantics := "access-semantics-v14"
	if options.WholeQueryCost {
		// Prior plans used different semijoin, grouping, EXISTS normalization,
		// cache environment fingerprinting, and materialization rules.
		semantics = "access-semantics-v25"
		if options.hasWhereExists {
			stats += "|exists-session=" + b.existsSessionIdentity()
		}
		if id := orderedProbeIdentity(b.DBCtx); id != "" {
			stats += "|ordered-probe=" + id
		}
	}
	if env := b.sessionEnvironmentFingerprint(); env != "" {
		stats += "|env=" + env
	}
	parts := []string{
		semantics,
		RecommendationModelVersion,
		logicalQueryFingerprint(query),
		design.fingerprint(true),
		stats,
		costModelFingerprint(NewCostContext(b.DBCtx).Cost),
		optimizeOptionsFingerprint(options),
	}
	if options.WholeQueryCost {
		if w := b.weedoutInputFingerprint(query, design); w != "" {
			parts = append(parts, w)
		}
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])
}

func hasQueryCacheIdentity(query *LogicalQuery) bool {
	return query != nil && query.Statement != nil && strings.TrimSpace(query.Statement.Text()) != ""
}

func (b *InternalWhatIfBackend) joinAccessPathCacheKey(table *LogicalTable, design *PhysicalDesign,
	constraints *PlanConstraints) string {
	if table == nil {
		return ""
	}
	tableKey := logicalRelationKey(table)
	info := b.tableInfoForLogical(table)
	stats := b.singleTableStatsFingerprint(tableKey, info)
	if stats == "" {
		return ""
	}
	nodeText := ""
	if table.Node != nil {
		if table.Node.StmtNode != nil {
			nodeText = table.Node.StmtNode.Text()
		}
		fingerprint, ok := accessNodeFingerprint(table.Node)
		if !ok {
			return ""
		}
		nodeText += "|" + fingerprint
	}
	constraintFingerprint := ""
	if constraints != nil {
		constraintFingerprint = constraints.Fingerprint()
	}
	parts := fmt.Sprintf("%s:%s:%s:%s:%s:%s:%s:%s", tableKey.Encode(), table.RealName, table.Alias, nodeText,
		design.tableFingerprint(tableKey, true), stats, tableEnvironmentFingerprint(info), constraintFingerprint)
	sum := sha256.Sum256([]byte(parts + "|" + costModelFingerprint(NewCostContext(b.DBCtx).Cost)))
	return hex.EncodeToString(sum[:])
}

// accessNodeFingerprint includes pushed predicates absent from a leaf's
// WhereExpr and occurrence-local dependencies absent from its SELECT list.
// Sorting copies keeps cache identity deterministic without mutating the IR.
func accessNodeFingerprint(node *explain.VirtualTable) (string, bool) {
	where, ok := accessExpressionFingerprint(node.GetWhereExpr())
	if !ok {
		return "", false
	}
	parts := []any{node.QueryBlockID, node.Distinct, node.HasWildcardProjection, where}
	if node.AllColumns != nil {
		columns := append([]string(nil), node.AllColumns.Items()...)
		sort.Strings(columns)
		parts = append(parts, columns)
	}
	for _, fields := range []*explain.VirtualFieldSet{node.SelectFields, node.JoinFields, node.GroupFields} {
		var columns []string
		if fields != nil {
			columns = fields.GetColumnNames()
		}
		parts = append(parts, columns)
	}
	var orderItems []string
	if node.OrderFields != nil {
		for _, field := range node.OrderFields.All() {
			if field == nil {
				orderItems = append(orderItems, "nil")
				continue
			}
			orderItems = append(orderItems, fmt.Sprintf("%s:%d:%t", field.Name(), field.FieldType, field.IsExpr))
		}
	}
	parts = append(parts, orderItems)
	if dnf := node.GetWhereDNF(); dnf != nil {
		parts = append(parts, fmt.Sprintf("overflow:%t", dnf.Overflow))
		var arms []string
		for _, conjunct := range dnf.Conjuncts {
			if conjunct == nil {
				arms = append(arms, "null")
				continue
			}
			var conditions []string
			for _, condition := range conjunct.OpConditions.Data() {
				if condition == nil {
					continue
				}
				value, ok := accessExpressionFingerprint(condition.Expr)
				if !ok {
					return "", false
				}
				if condition.Expr == nil {
					encoded, err := json.Marshal(condition.Value)
					if err != nil {
						return "", false
					}
					value = string(encoded)
				}
				encoded, _ := json.Marshal([]string{condition.SchemaL, condition.TableL, condition.RealTableL, condition.ColumnL,
					fmt.Sprint(condition.Code), fmt.Sprint(condition.Op), value})
				conditions = append(conditions, string(encoded))
			}
			for _, condition := range conjunct.OtherConditions.Data() {
				value, ok := accessExpressionFingerprint(condition)
				if !ok {
					return "", false
				}
				conditions = append(conditions, value)
			}
			sort.Strings(conditions)
			encoded, _ := json.Marshal(conditions)
			arms = append(arms, string(encoded))
		}
		sort.Strings(arms)
		encoded, _ := json.Marshal(arms)
		parts = append(parts, string(encoded))
	}
	encoded, _ := json.Marshal(parts)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), true
}

func (b *InternalWhatIfBackend) getJoinAccessPath(key string) (*joinMemoEntry, bool) {
	if b == nil || b.accessCache == nil || key == "" {
		return nil, false
	}
	b.accessCache.mu.RLock()
	entry := b.accessCache.entries[key]
	b.accessCache.mu.RUnlock()
	if entry == nil {
		b.accessCache.misses.Add(1)
		return nil, false
	}
	b.accessCache.hits.Add(1)
	return &joinMemoEntry{plan: clonePlanNode(entry.plan), confidence: entry.confidence,
		warnings: append([]string(nil), entry.warnings...), scanAlternative: clonePlanNode(entry.scanAlternative)}, true
}

func (b *InternalWhatIfBackend) putJoinAccessPath(key string, entry *joinMemoEntry) {
	if b == nil || b.accessCache == nil || key == "" || entry == nil {
		return
	}
	b.accessCache.mu.Lock()
	b.accessCache.entries[key] = &joinMemoEntry{plan: clonePlanNode(entry.plan), confidence: entry.confidence,
		warnings: append([]string(nil), entry.warnings...), scanAlternative: clonePlanNode(entry.scanAlternative)}
	b.accessCache.mu.Unlock()
}

func (b *InternalWhatIfBackend) cachedJoinSubsetRows(query *LogicalQuery, baseRows []int64) (map[int]int64, float64, []string) {
	if !hasQueryCacheIdentity(query) {
		return b.estimateJoinSubsetRows(query, baseRows)
	}
	keyText := logicalQueryFingerprint(query) + "|" + b.joinCardinalityStatsFingerprint(query) + fmt.Sprintf("|%v", baseRows)
	sum := sha256.Sum256([]byte(keyText))
	key := hex.EncodeToString(sum[:])
	if b.cardinalityCache != nil {
		b.cardinalityCache.mu.RLock()
		memo, ok := b.cardinalityCache.entries[key]
		b.cardinalityCache.mu.RUnlock()
		if ok {
			b.cardinalityCache.hits.Add(1)
			return cloneSubsetRows(memo.rows), memo.confidence, append([]string(nil), memo.warnings...)
		}
		b.cardinalityCache.misses.Add(1)
	}
	rows, confidence, warnings := b.estimateJoinSubsetRows(query, baseRows)
	if b.cardinalityCache != nil {
		b.cardinalityCache.mu.Lock()
		b.cardinalityCache.entries[key] = joinCardinalityMemo{
			rows: cloneSubsetRows(rows), confidence: confidence, warnings: append([]string(nil), warnings...),
		}
		b.cardinalityCache.mu.Unlock()
	}
	return rows, confidence, warnings
}

func (b *InternalWhatIfBackend) joinCardinalityStatsFingerprint(query *LogicalQuery) string {
	if query == nil {
		return ""
	}
	buf := make([]byte, 0, 128)
	appendJoinEndpointStats := func(buf []byte, ref ColumnRef) []byte {
		if ref.TableID < 0 || ref.TableID >= len(query.Tables) {
			return append(buf, "oob"...)
		}
		table := query.Tables[ref.TableID]
		info := b.tableInfoForLogical(table)
		col := ref.Column
		if info == nil && table != nil && table.SourceQuery != nil {
			info, col = b.resolveCTEOutputColumn(table, col)
		}
		if info == nil {
			buf = append(buf, "nil:"...)
			return append(buf, col...)
		}
		rows := info.GetTableRows()
		if stats := info.GetColumnStats(strings.ToLower(col)); stats != nil && stats.DistinctCount > 0 {
			buf = append(buf, "c:"...)
			buf = strconv.AppendInt(buf, rows, 10)
			buf = append(buf, ':')
			return strconv.AppendInt(buf, stats.DistinctCount, 10)
		}
		for _, index := range info.GetVirtualIndexes() {
			if index == nil || len(index.ColumnsL) == 0 || !strings.EqualFold(index.ColumnsL[0], col) || index.Statistics == nil {
				continue
			}
			card := index.Statistics.Cardinality
			if len(index.Statistics.PrefixCardinalities) > 0 {
				card = index.Statistics.PrefixCardinalities[0]
			}
			if card > 0 {
				buf = append(buf, "i:"...)
				buf = strconv.AppendInt(buf, rows, 10)
				buf = append(buf, ':')
				return strconv.AppendInt(buf, card, 10)
			}
		}
		buf = append(buf, "r:"...)
		buf = strconv.AppendInt(buf, rows, 10)
		buf = append(buf, ':')
		return append(buf, col...)
	}
	for _, predicate := range query.Joins {
		if !isEquiJoinPredicate(predicate) {
			buf = append(buf, "ne:"...)
			buf = strconv.AppendInt(buf, int64(predicate.Op), 10)
			buf = append(buf, ';')
			continue
		}
		buf = append(buf, "eq:"...)
		buf = appendJoinEndpointStats(buf, predicate.Left)
		buf = append(buf, '=')
		buf = appendJoinEndpointStats(buf, predicate.Right)
		buf = append(buf, ';')
	}
	return string(buf)
}

func cloneSubsetRows(rows map[int]int64) map[int]int64 {
	clone := make(map[int]int64, len(rows))
	for key, value := range rows {
		clone[key] = value
	}
	return clone
}

func logicalQueryFingerprint(query *LogicalQuery) string {
	if query == nil {
		return ""
	}
	parts := []string{fmt.Sprintf("%T", query.Statement)}
	if query.existsLimitRemoved {
		parts = append(parts, "exists-membership-without-limit")
	}
	if query.existsModifiersRemoved {
		parts = append(parts, "exists-membership-normalized-modifiers")
	}
	if len(query.redundantExistsExprs) > 0 {
		parts = append(parts, fmt.Sprintf("exists-dedup:%d", len(query.redundantExistsExprs)))
	}
	if query.Statement != nil {
		parts = append(parts, strings.TrimSpace(query.Statement.Text()))
	}
	if query.Root != nil {
		parts = append(parts, fmt.Sprintf("block:%d:case:%d", query.Root.QueryBlockID, query.Root.Canonicalizer().Mode()))
	}
	for _, table := range query.Tables {
		if table != nil {
			block := 0
			if table.Node != nil {
				block = table.Node.QueryBlockID
			}
			parts = append(parts, fmt.Sprintf("t:%d:%d:%s:%s:%s:%s:%s", table.ID, block, logicalRelationKey(table).Encode(), table.Alias, table.RealName, table.CTEName, table.DerivedName))
		}
	}
	for _, join := range query.Joins {
		parts = append(parts, fmt.Sprintf("j:%d.%s=%d.%s", join.Left.TableID, join.Left.Column, join.Right.TableID, join.Right.Column))
	}
	if query.CTE != nil {
		parts = append(parts, "cte:"+query.CTE.Name)
	}
	if query.SetOp != nil {
		parts = append(parts, fmt.Sprintf("set:%v", query.SetOp.Operators))
		for _, branch := range query.SetOp.Branches {
			if branch != nil && branch.Root != nil {
				parts = append(parts, fmt.Sprintf("branch-block:%d", branch.Root.QueryBlockID))
			}
		}
	}
	if query.DML != nil {
		parts = append(parts, fmt.Sprintf("dml:%v", query.DML.Kind))
		for _, target := range query.DML.Targets {
			parts = append(parts, fmt.Sprintf("dml-target:%d:%s:%s:%s:%v",
				target.TableID, target.Relation.Encode(), target.Table, target.Alias, target.UpdatedColumns))
		}
		if query.DML.Read != nil {
			parts = append(parts, "dml-read:"+logicalQueryFingerprint(query.DML.Read))
		}
	}
	return strings.Join(parts, ";")
}

func tableStatsFingerprint(tableInfos map[relation.Key]*db.TableInfo) string {
	return composeStatsFingerprint(nil, tableInfos)
}

func planningStatsFingerprint(tableInfos map[relation.Key]*db.TableInfo, _ bool) string {
	return composeStatsFingerprint(nil, tableInfos)
}

func cacheStatsFingerprint(tableInfos map[relation.Key]*db.TableInfo, _ bool) string {
	return composeStatsFingerprint(nil, tableInfos)
}

// composeStatsFingerprint builds a deterministic Merkle fingerprint over
// tableInfos, reusing each table's precomputed strongly-typed snapshot
// fingerprint when info is an immutable borrowed snapshot registered on ctx.
func composeStatsFingerprint(ctx *db.DBContext, infos map[relation.Key]*db.TableInfo) string {
	var goCtx context.Context
	if ctx != nil {
		goCtx = ctx.Context
	}
	if goCtx != nil && goCtx.Err() != nil {
		return ""
	}
	keys := make([]relation.Key, 0, len(infos))
	for key := range infos {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Encode() < keys[j].Encode() })
	digest := sha256.New()
	var buffer []byte
	for i, key := range keys {
		if goCtx != nil && goCtx.Err() != nil {
			return ""
		}
		buffer = buffer[:0]
		if i > 0 {
			buffer = append(buffer, '|')
		}
		buffer = append(buffer, key.Encode()...)
		buffer = append(buffer, ':')
		info := infos[key]
		if info == nil {
			buffer = append(buffer, "nil"...)
			digest.Write(buffer)
			continue
		}
		fp, cacheable, ok := ctx.PrecomputedSnapshotFingerprint(key, info)
		if !ok {
			fp, cacheable = db.ComputeTableInfoFingerprint(goCtx, info)
		}
		if !cacheable || fp == "" {
			return ""
		}
		buffer = append(buffer, fp...)
		digest.Write(buffer)
	}
	sum := digest.Sum(nil)
	return hex.EncodeToString(sum[:8])
}

func costModelFingerprint(model *costModel) string {
	if model == nil {
		return ""
	}
	return fmt.Sprintf("%.8f:%.8f:%.8f:%.8f:%.8f:%.8f:%.8f:%.8f",
		model.MemoryBlockReadCost, model.IOBlockReadCost, model.RowEvaluateCost, model.KeyCompareCost,
		model.DiskTempTableCreateCost, model.DiskTempTableRowCost,
		model.MemoryTempTableCreateCost, model.MemoryTempTableRowCost)
}

func optimizerSwitchesFingerprint(s *db.OptimizerSwitches) string {
	if s == nil {
		return ""
	}
	return fmt.Sprintf("sj=%d/%d:ie=%t:cf=%t:im=%t,%t,%t,%t:ecp=%t:icp=%t:mrr=%t,%t:bka=%t:bnl=%t:inv=%t:ss=%t:hj=%t:sq=%t:dm=%t:poi=%t",
		s.SemijoinKnown, s.SemijoinEnabled, s.UseIndexExtensions, s.ConditionFanoutFilter,
		s.IndexMerge, s.IndexMergeUnion, s.IndexMergeSort, s.IndexMergeIntersection,
		s.EngineConditionPushdown, s.IndexConditionPushdown, s.MRR, s.MRRCostBased,
		s.BatchedKeyAccess, s.BlockNestedLoop, s.UseInvisibleIndexes, s.SkipScan,
		s.HashJoin, s.Subquery, s.DerivedMerge, s.PreferOrderingIndex)
}

func tableEnvironmentFingerprint(info *db.TableInfo) string {
	if info == nil || info.Stats == nil {
		return ""
	}
	return fmt.Sprintf("bp=%d:jb=%d:rr=%d:heap=%d:sw=%s",
		info.Stats.BufferPoolSize, info.Stats.JoinBufferSize, info.Stats.ReadRndBufferSize,
		info.Stats.MaxHeapTableSize, optimizerSwitchesFingerprint(info.Stats.OptimizerSwitches))
}

func (b *InternalWhatIfBackend) sessionEnvironmentFingerprint() string {
	if b == nil || len(b.TableInfos) == 0 {
		return ""
	}
	keys := make([]relation.Key, 0, len(b.TableInfos))
	for key := range b.TableInfos {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Encode() < keys[j].Encode() })
	var parts []string
	for _, key := range keys {
		if env := tableEnvironmentFingerprint(b.TableInfos[key]); env != "" {
			parts = append(parts, key.Encode()+":"+env)
		}
	}
	return strings.Join(parts, ";")
}

func optimizeOptionsFingerprint(options OptimizeOptions) string {
	constraintFingerprint := ""
	if options.PlanConstraints != nil {
		constraintFingerprint = options.PlanConstraints.Fingerprint()
	}
	return fmt.Sprintf("%d:%d:%d:%d:%d:%d:%t:%t:%t:%d:%s", options.RecursiveCTEMaxIterations,
		options.RecursiveCTEMemoryBytes, options.RecursiveCTEDefaultRowWidth,
		options.BKAJoinBufferBytes, options.MRRBufferBytes, options.BKAMinOuterRows,
		options.DisableBKA, options.DisableMRR, options.WholeQueryCost,
		options.MaxExistenceProbeDepth, constraintFingerprint)
}

func cloneQueryPlanEstimate(plan *QueryPlanEstimate) *QueryPlanEstimate {
	if plan == nil {
		return nil
	}
	clone := *plan
	clone.Root = clonePlanNode(plan.Root)
	clone.UsedIndexes = append([]IndexRef(nil), plan.UsedIndexes...)
	clone.Warnings = append([]string(nil), plan.Warnings...)
	clone.Unsupported = append([]string(nil), plan.Unsupported...)
	return &clone
}

func clonePlanNode(node *PlanNode) *PlanNode {
	if node == nil {
		return nil
	}
	clone := *node
	clone.Children = make([]*PlanNode, len(node.Children))
	for i, child := range node.Children {
		clone.Children[i] = clonePlanNode(child)
	}
	clone.UsedIndexes = append([]IndexRef(nil), node.UsedIndexes...)
	clone.Properties.Ordering = append([]OrderKey(nil), node.Properties.Ordering...)
	clone.Properties.ParameterizedBy = append([]string(nil), node.Properties.ParameterizedBy...)
	clone.Details = make(map[string]any, len(node.Details))
	for key, value := range node.Details {
		clone.Details[key] = cloneDetailValue(value)
	}
	return &clone
}

func cloneDetailValue(value any) any {
	switch v := value.(type) {
	case []string:
		if v == nil {
			return []string(nil)
		}
		out := make([]string, len(v))
		copy(out, v)
		return out
	case []bool:
		if v == nil {
			return []bool(nil)
		}
		out := make([]bool, len(v))
		copy(out, v)
		return out
	case []int:
		if v == nil {
			return []int(nil)
		}
		out := make([]int, len(v))
		copy(out, v)
		return out
	case []int64:
		if v == nil {
			return []int64(nil)
		}
		out := make([]int64, len(v))
		copy(out, v)
		return out
	case []uint64:
		if v == nil {
			return []uint64(nil)
		}
		out := make([]uint64, len(v))
		copy(out, v)
		return out
	case []float64:
		if v == nil {
			return []float64(nil)
		}
		out := make([]float64, len(v))
		copy(out, v)
		return out
	case []any:
		if v == nil {
			return []any(nil)
		}
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = cloneDetailValue(item)
		}
		return out
	case map[string]any:
		if v == nil {
			return map[string]any(nil)
		}
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = cloneDetailValue(item)
		}
		return out
	case map[string]string:
		if v == nil {
			return map[string]string(nil)
		}
		out := make(map[string]string, len(v))
		for key, item := range v {
			out[key] = item
		}
		return out
	case map[string]bool:
		if v == nil {
			return map[string]bool(nil)
		}
		out := make(map[string]bool, len(v))
		for key, item := range v {
			out[key] = item
		}
		return out
	default:
		return value
	}
}
