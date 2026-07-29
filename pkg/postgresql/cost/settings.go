// Package cost implements PostgreSQL-only whole-query cost providers and
// provider identity checks.
package cost

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	pginternal "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/cost/internal"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
)

// SettingsFromPlanningContext parses the captured PostgreSQL planner GUCs
// consumed by the internal model. Unspecified values retain PostgreSQL 16/17
// defaults.
func SettingsFromPlanningContext(planning pgdb.PlanningContext) (pginternal.Settings, error) {
	settings := pginternal.DefaultSettings()
	for _, setting := range planning.PlannerSettings {
		switch setting.Name {
		case "seq_page_cost", "random_page_cost", "cpu_tuple_cost", "cpu_index_tuple_cost", "cpu_operator_cost", "effective_cache_size", "work_mem", "parallel_setup_cost", "parallel_tuple_cost", "min_parallel_index_scan_size":
		default:
			continue
		}
		value, err := strconv.ParseFloat(setting.Setting, 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
			return pginternal.Settings{}, fmt.Errorf("invalid PostgreSQL planner setting %s", setting.Name)
		}
		switch setting.Name {
		case "seq_page_cost":
			settings.SeqPageCost = value
		case "random_page_cost":
			settings.RandomPageCost = value
		case "cpu_tuple_cost":
			settings.CPUTupleCost = value
		case "cpu_index_tuple_cost":
			settings.CPUIndexTupleCost = value
		case "cpu_operator_cost":
			settings.CPUOperatorCost = value
		case "effective_cache_size":
			bytes, err := settingBytes(value, setting.Unit)
			if err != nil {
				return pginternal.Settings{}, fmt.Errorf("invalid PostgreSQL planner setting %s: %w", setting.Name, err)
			}
			settings.EffectiveCachePages = bytes / 8192
		case "work_mem":
			bytes, err := settingBytes(value, setting.Unit)
			if err != nil {
				return pginternal.Settings{}, fmt.Errorf("invalid PostgreSQL planner setting %s: %w", setting.Name, err)
			}
			settings.WorkMemBytes = bytes
		case "parallel_setup_cost":
			settings.ParallelSetupCost = value
		case "parallel_tuple_cost":
			settings.ParallelTupleCost = value
		case "min_parallel_index_scan_size":
			bytes, err := settingBytes(value, setting.Unit)
			if err != nil {
				return pginternal.Settings{}, fmt.Errorf("invalid PostgreSQL planner setting %s: %w", setting.Name, err)
			}
			settings.MinParallelIndexPages = bytes / 8192
		}
	}
	return settings, nil
}

func settingBytes(value float64, unit string) (float64, error) {
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "", "b":
		return value, nil
	case "kb":
		return value * 1024, nil
	case "8kb":
		return value * 8192, nil
	case "mb":
		return value * 1024 * 1024, nil
	case "gb":
		return value * 1024 * 1024 * 1024, nil
	default:
		return 0, fmt.Errorf("unsupported unit %q", unit)
	}
}
