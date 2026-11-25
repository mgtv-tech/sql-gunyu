//go:build soak

package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
)

// canonicalIDs removes invocation-specific ID spellings while preserving references
// to objects with distinct payloads. Costs, rules, SQL, targets and statistics stay intact.
func canonicalIDs(v any) any {
	objects := map[string][]map[string]any{}
	var collect func(any)
	collect = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if id, ok := x["id"].(string); ok {
				objects[id] = append(objects[id], x)
			}
			for _, v := range x {
				collect(v)
			}
		case []any:
			for _, v := range x {
				collect(v)
			}
		}
	}
	collect(v)
	var shape func(any) any
	shape = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			y := map[string]any{}
			for k, v := range x {
				if k == "id" {
					continue
				}
				y[k] = shape(v)
			}
			return y
		case []any:
			y := make([]any, len(x))
			for i, v := range x {
				y[i] = shape(v)
			}
			return y
		case string:
			if _, ok := objects[x]; ok {
				return "<object-reference>"
			}
		}
		return v
	}
	ids := map[string]string{}
	for id, variants := range objects {
		unique := map[string]bool{}
		for _, obj := range variants {
			b, _ := json.Marshal(shape(obj))
			unique[string(b)] = true
		}
		keys := make([]string, 0, len(unique))
		for key := range unique {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		b, _ := json.Marshal(keys)
		ids[id] = fmt.Sprintf("semantic-object/%x", sha256.Sum256(b))
	}
	var rewrite func(any) any
	rewrite = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			y := map[string]any{}
			for k, v := range x {
				if newKey, ok := ids[k]; ok {
					k = newKey
				}
				y[k] = rewrite(v)
			}
			return y
		case []any:
			y := make([]any, len(x))
			for i, v := range x {
				y[i] = rewrite(v)
			}
			return y
		case string:
			if id, ok := ids[x]; ok {
				return id
			}
		}
		return v
	}
	return rewrite(v)
}
