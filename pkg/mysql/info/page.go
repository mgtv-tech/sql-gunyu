package info

import (
	"context"
	"fmt"
	"math"

	"gorm.io/gorm"
)

// PageConfig holds InnoDB page configuration and calculated metrics
type PageConfig struct {
	// MySQL configuration
	PageSize   int64   // InnoDB page size in bytes (4KB, 8KB, 16KB, 32KB, 64KB)
	FillFactor float64 // Percentage of page used (default ~93.75% = 15/16)

	// Table-specific metrics
	AvgRowLength int64 // Average row size in bytes from INFORMATION_SCHEMA
	DataLength   int64 // Total data size in bytes
	TotalRows    int64 // Total number of rows

	// Calculated values
	UsableSpace    int64 // Usable space per page after overhead
	RowsPerPage    int64 // Calculated rows that fit per page
	EstimatedPages int64 // Total pages needed for the table
}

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

// GetPageConfig retrieves InnoDB page configuration and calculates dynamic page metrics
func GetPageConfig(ctx context.Context, db *gorm.DB, database, tableName string, totalRows int64) (*PageConfig, error) {
	config := &PageConfig{
		PageSize:   DefaultPageSize,
		FillFactor: DefaultFillFactor,
		TotalRows:  totalRows,
	}

	// Get InnoDB page size from system variable
	var pageSize int64
	err := db.WithContext(ctx).Raw("SELECT @@innodb_page_size").Scan(&pageSize).Error
	if err == nil && pageSize > 0 {
		config.PageSize = pageSize
	}

	// Get fill factor from system variable (MySQL 8.0+)
	var fillFactorPercent int64
	err = db.WithContext(ctx).Raw("SELECT @@innodb_fill_factor").Scan(&fillFactorPercent).Error
	if err == nil && fillFactorPercent > 0 {
		config.FillFactor = float64(fillFactorPercent) / 100.0
	}

	// Get table-specific metrics from INFORMATION_SCHEMA
	err = config.getTableMetrics(ctx, db, database, tableName)
	if err != nil {
		return nil, fmt.Errorf("failed to get table metrics: %w", err)
	}

	// Calculate usable space per page
	config.UsableSpace = int64(float64(config.PageSize-PageOverhead) * config.FillFactor)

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

	return config, nil
}

// getTableMetrics retrieves table-specific metrics from INFORMATION_SCHEMA
func (pc *PageConfig) getTableMetrics(ctx context.Context, db *gorm.DB, database, tableName string) error {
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

// GetRowsPerPage returns the calculated rows per page for a table
func (pc *PageConfig) GetRowsPerPage() int64 {
	return pc.RowsPerPage
}

// GetEstimatedPages returns the calculated total pages for a table
func (pc *PageConfig) GetEstimatedPages() int64 {
	return pc.EstimatedPages
}
