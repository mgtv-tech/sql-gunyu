package db

import (
	"context"
	"fmt"
	"math"
	"strings"

	"gorm.io/gorm"

	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

const (
	// InnoDB page overhead (FIL Header + FIL Trailer)
	PageOverhead = 46 // 38 bytes header + 8 bytes trailer

	// Default InnoDB page size (16KB)
	DefaultPageSize = 16384

	// Default fill factor (InnoDB keeps 1/16 free for future growth)
	DefaultFillFactor = 0.9375 // 15/16

	// Minimum row length to prevent division by zero
	MinRowLength = 10
)

// GetPageConfig retrieves InnoDB page configuration and calculates dynamic page metrics.
// The version is unknown, so @@innodb_fill_factor is still queried and a missing
// variable is ignored. Known MySQL versions before 5.7 use getPageConfig, which
// skips that variable and keeps DefaultFillFactor.
func GetPageConfig(ctx context.Context, db *gorm.DB, database, tableName string, totalRows int64) (*PageConfig, error) {
	config, _, err := getPageConfig(ctx, db, database, tableName, totalRows, nil)
	return config, err
}

// The second result is the page size actually read, independent of the
// default geometry used when estimating sample statistics.
func getPageConfig(ctx context.Context, db *gorm.DB, database, tableName string, totalRows int64, version *util.MySQLVersion) (*PageConfig, int64, error) {
	ctx = samplingContext(ctx, db)
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	if db == nil {
		return nil, 0, fmt.Errorf("database handle is nil")
	}
	config := &PageConfig{
		PageSize:   DefaultPageSize,
		FillFactor: DefaultFillFactor,
		TotalRows:  totalRows,
	}

	// Get InnoDB page size from system variable
	var pageSize int64
	err := db.WithContext(ctx).Raw("SELECT @@innodb_page_size").Scan(&pageSize).Error
	if err != nil {
		if ctxErr := contextFailure(ctx, err); ctxErr != nil {
			return nil, 0, ctxErr
		}
		pageSize = 0
	} else if pageSize > 0 {
		config.PageSize = pageSize
	} else {
		pageSize = 0
	}

	// innodb_fill_factor exists on MySQL 5.7+. MySQL 5.6 has no such variable;
	// unknown versions and MariaDB still query it and ignore errors.
	if version == nil || !version.BeforeMySQL57() {
		var fillFactorPercent int64
		err = db.WithContext(ctx).Raw("SELECT @@innodb_fill_factor").Scan(&fillFactorPercent).Error
		if err != nil {
			if ctxErr := contextFailure(ctx, err); ctxErr != nil {
				return nil, 0, ctxErr
			}
		} else if fillFactorPercent > 0 {
			config.FillFactor = float64(fillFactorPercent) / 100.0
		}
	}

	// Get table-specific metrics from INFORMATION_SCHEMA
	err = fillTableMetrics(ctx, db, database, tableName, config)
	if err != nil {
		if ctxErr := contextFailure(ctx, err); ctxErr != nil {
			return nil, 0, ctxErr
		}
		return nil, 0, fmt.Errorf("failed to get table metrics: %w", err)
	}

	finalizePageConfig(config)
	return config, pageSize, nil
}

// getPageConfigFromTableMeta derives InnoDB page geometry directly from an
// already-collected TableMeta without issuing extra catalog/variable queries.
func getPageConfigFromTableMeta(_ context.Context, _ *gorm.DB, tableMeta *TableMeta, _ *util.MySQLVersion) (*PageConfig, int64) {
	if tableMeta == nil {
		return nil, 0
	}
	config := &PageConfig{
		PageSize:     DefaultPageSize,
		FillFactor:   DefaultFillFactor,
		TotalRows:    tableMeta.Rows,
		AvgRowLength: tableMeta.AvgRowLength,
		DataLength:   tableMeta.DataLength,
	}
	if config.AvgRowLength == 0 && config.TotalRows > 0 && config.DataLength > 0 {
		config.AvgRowLength = config.DataLength / config.TotalRows
	}
	if config.AvgRowLength == 0 {
		config.AvgRowLength = config.PageSize / 150
	}
	finalizePageConfig(config)
	return config, 0
}

// pageConfigWithPageSize returns a copy of base (or derives one from tableMeta)
// with its derived page geometry recomputed for the observed InnoDB pageSize.
func pageConfigWithPageSize(base *PageConfig, tableMeta *TableMeta, pageSize int64) *PageConfig {
	if pageSize <= 0 {
		return base
	}
	var config PageConfig
	if base != nil {
		config = *base
	} else if tableMeta != nil {
		config = PageConfig{
			FillFactor:   DefaultFillFactor,
			TotalRows:    tableMeta.Rows,
			AvgRowLength: tableMeta.AvgRowLength,
			DataLength:   tableMeta.DataLength,
		}
	} else {
		config = PageConfig{
			FillFactor: DefaultFillFactor,
		}
	}
	if config.FillFactor <= 0 {
		config.FillFactor = DefaultFillFactor
	}
	config.PageSize = pageSize
	if (tableMeta != nil && tableMeta.AvgRowLength == 0) || config.AvgRowLength == 0 {
		if config.TotalRows > 0 && config.DataLength > 0 {
			config.AvgRowLength = config.DataLength / config.TotalRows
		} else {
			config.AvgRowLength = config.PageSize / 150
		}
	}
	finalizePageConfig(&config)
	return &config
}

func finalizePageConfig(config *PageConfig) {
	if config == nil {
		return
	}
	if config.PageSize <= 0 {
		config.PageSize = DefaultPageSize
	}
	if config.FillFactor <= 0 {
		config.FillFactor = DefaultFillFactor
	}
	// Calculate usable space per page
	config.UsableSpace = int64(float64(config.PageSize-PageOverhead) * config.FillFactor)
	if config.UsableSpace < 0 {
		config.UsableSpace = 0
	}

	// Calculate rows per page based on actual row size
	if config.AvgRowLength < MinRowLength {
		config.AvgRowLength = MinRowLength
	}
	config.RowsPerPage = config.UsableSpace / config.AvgRowLength

	// Ensure minimum of 1 row per page
	if config.RowsPerPage < 1 {
		config.RowsPerPage = 1
	}

	// Calculate total pages needed
	if config.RowsPerPage > 0 {
		config.EstimatedPages = (config.TotalRows + config.RowsPerPage - 1) / config.RowsPerPage
	} else {
		config.EstimatedPages = config.TotalRows
	}
}

// For uncompressed, unpartitioned MySQL 8.0+ InnoDB tables, TABLES.DATA_LENGTH
// estimates the bytes allocated to the clustered index. Compressed tables
// can use a different page size, and partitions have their own populations.
func hasClusteredAllocation(meta *TableMeta, version util.MySQLVersion) bool {
	if meta == nil || !version.IsMySQL() || !mysqlVersionAtLeast(&version, 8, 0, 0) || !strings.EqualFold(meta.Engine, "InnoDB") ||
		len(meta.Partitions) != 0 || meta.DataLength <= 0 {
		return false
	}
	switch strings.ToLower(meta.RowFormat) {
	case "dynamic", "compact", "redundant":
		return true
	}
	return false
}

func clusteredAllocationPages(dataLength, pageSize int64) int64 {
	switch pageSize {
	case 4 << 10, 8 << 10, 16 << 10, 32 << 10, 64 << 10:
		if dataLength > 0 && dataLength%pageSize == 0 {
			return dataLength / pageSize
		}
	}
	return 0
}

// getTableMetrics retrieves table-specific metrics from INFORMATION_SCHEMA
func fillTableMetrics(ctx context.Context, db *gorm.DB, database, tableName string, pc *PageConfig) error {
	var result struct {
		AvgRowLength int64 `gorm:"column:AVG_ROW_LENGTH"`
		DataLength   int64 `gorm:"column:DATA_LENGTH"`
		TableRows    int64 `gorm:"column:TABLE_ROWS"`
	}

	// Query INFORMATION_SCHEMA.TABLES
	query := `
		SELECT
			AVG_ROW_LENGTH,
			DATA_LENGTH,
			TABLE_ROWS
		FROM INFORMATION_SCHEMA.TABLES
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
	`

	err := db.WithContext(ctx).Raw(query, database, tableName).Scan(&result).Error
	if err != nil {
		return fmt.Errorf("failed to query table metrics: %w", err)
	}

	pc.AvgRowLength = result.AvgRowLength
	pc.DataLength = result.DataLength

	// Use TABLE_ROWS if TotalRows is not set
	if pc.TotalRows == 0 && result.TableRows > 0 {
		pc.TotalRows = result.TableRows
	}

	// Fallback: if AVG_ROW_LENGTH is not available, calculate from DATA_LENGTH
	if pc.AvgRowLength == 0 && pc.TotalRows > 0 && pc.DataLength > 0 {
		pc.AvgRowLength = pc.DataLength / pc.TotalRows
	}

	// Final fallback: use a reasonable default
	if pc.AvgRowLength == 0 {
		// Estimate based on page size (assume 100-200 rows per page)
		pc.AvgRowLength = pc.PageSize / 150
	}

	return nil
}

// CalculateIndexPages calculates the number of pages needed for an index
func CalculateIndexPages(totalRows int64, avgKeyLength int64, pageSize int64, fillFactor float64) int64 {
	if totalRows == 0 || avgKeyLength == 0 {
		return 0
	}

	// InnoDB index entry = key + 6-byte pointer
	entrySize := avgKeyLength + 6

	// Calculate usable space per page
	usableSpace := int64(float64(pageSize-PageOverhead) * fillFactor)

	// Calculate entries per page
	entriesPerPage := usableSpace / entrySize
	if entriesPerPage < 1 {
		entriesPerPage = 1
	}

	// Calculate total leaf pages
	leafPages := (totalRows + entriesPerPage - 1) / entriesPerPage

	// Add non-leaf pages (approximately 1% overhead for B+tree structure)
	totalPages := int64(math.Ceil(float64(leafPages) * 1.01))

	return totalPages
}
