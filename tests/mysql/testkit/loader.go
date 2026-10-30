package testkit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// Root locates committed fixtures independently of the process working directory.
func Root() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		panic("cannot locate fixture root")
	}
	return filepath.Join(filepath.Dir(file), "..", "testdata")
}

// Decode rejects duplicate keys, unknown fields, and trailing JSON documents.
func Decode(raw []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if err := uniqueValue(d); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return fmt.Errorf("trailing JSON: %v", err)
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(out)
}

func uniqueValue(d *json.Decoder) error {
	token, err := d.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok {
				return fmt.Errorf("invalid object key")
			}
			if seen[name] {
				return fmt.Errorf("duplicate JSON key %q", name)
			}
			seen[name] = true
			if err := uniqueValue(d); err != nil {
				return err
			}
		}
	case '[':
		for d.More() {
			if err := uniqueValue(d); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter %q", delim)
	}
	_, err = d.Token()
	return err
}

// Read confines references to an owned directory and refuses symlinks.
func Read(root, ref, owner string, out any) error {
	if !fs.ValidPath(ref) || !strings.HasPrefix(ref, owner+"/") || strings.Contains(ref, "\\") || filepath.Ext(ref) != ".json" {
		return fmt.Errorf("invalid %s reference %q", owner, ref)
	}
	current := root
	for _, part := range strings.Split(ref, "/") {
		current = filepath.Join(current, part)
		stat, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if stat.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink reference %q", ref)
		}
	}
	raw, err := os.ReadFile(current)
	if err != nil {
		return err
	}
	if err := Decode(raw, out); err != nil {
		return fmt.Errorf("%s: %w", ref, err)
	}
	return nil
}

// Load validates all groups before selecting offline runs or live-only assets.
// The live suite loads contracts; it never represents an offline acceptance run.
func Load(root, suite, prefix string) ([]Scenario, error) {
	if suite != "static" && suite != "dynamic" && suite != "analyze" && suite != "live" {
		return nil, fmt.Errorf("unknown suite %q", suite)
	}
	var selected []Scenario
	seen := map[string]bool{}
	err := filepath.WalkDir(filepath.Join(root, "scenarios"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink scenario %s", path)
		}
		if entry.IsDir() {
			return nil
		}
		if filepath.Ext(path) != ".json" {
			return fmt.Errorf("unowned scenario file %s", path)
		}
		ref, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		var group ScenarioGroup
		if err := Read(root, filepath.ToSlash(ref), "scenarios", &group); err != nil {
			return err
		}
		if group.SchemaVersion != 1 || len(group.Cases) == 0 {
			return fmt.Errorf("%s: invalid or empty scenario group", ref)
		}
		for _, s := range group.Cases {
			s.Path = filepath.ToSlash(ref)
			if err := Validate(s); err != nil {
				return fmt.Errorf("%s case=%s: %w", ref, s.ID, err)
			}
			if seen[s.ID] {
				return fmt.Errorf("duplicate case ID %q", s.ID)
			}
			seen[s.ID] = true
			if _, err := Resolve(root, s.Input); err != nil {
				return fmt.Errorf("%s case=%s: %w", ref, s.ID, err)
			}
			matches := len(s.Expectations[suite]) > 0
			if suite == "live" {
				matches = s.Input.Execution == "live"
			}
			if matches && strings.HasPrefix(s.ID, prefix) {
				selected = append(selected, s)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("zero %s cases selected by literal prefix %q", suite, prefix)
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].ID < selected[j].ID })
	return selected, nil
}
