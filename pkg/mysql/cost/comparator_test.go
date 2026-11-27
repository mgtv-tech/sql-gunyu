package cost

import (
	"testing"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/stretchr/testify/assert"
)

func TestHistogramComparator_NumericComparison(t *testing.T) {
	histogram := &db.Histogram{
		DataType: "numeric",
	}
	comp := NewHistogramComparator(histogram)

	// Integer comparisons
	assert.Equal(t, -1, comp.Compare(1, 2))
	assert.Equal(t, 0, comp.Compare(5, 5))
	assert.Equal(t, 1, comp.Compare(10, 5))

	// Float comparisons
	assert.Equal(t, -1, comp.Compare(1.5, 2.5))
	assert.Equal(t, 0, comp.Compare(3.14, 3.14))
	assert.Equal(t, 1, comp.Compare(5.5, 2.2))

	// Mixed int/float
	assert.Equal(t, -1, comp.Compare(1, 1.5))
	assert.Equal(t, 1, comp.Compare(2.0, 1))

	// Helper methods
	assert.True(t, comp.LT(1, 2))
	assert.False(t, comp.LT(2, 1))
	assert.True(t, comp.GT(10, 5))
	assert.True(t, comp.Equal(5, 5.0))
	assert.True(t, comp.ValueInRange(5, 1, 10))
	assert.False(t, comp.ValueInRange(15, 1, 10))
}

func TestHistogramComparator_StringComparison_CaseSensitive(t *testing.T) {
	histogram := &db.Histogram{
		DataType:      "string",
		CollationName: "utf8mb4_bin", // Binary/case-sensitive
	}
	comp := NewHistogramComparator(histogram)

	// Basic string comparison
	assert.Equal(t, -1, comp.Compare("apple", "banana"))
	assert.Equal(t, 0, comp.Compare("hello", "hello"))
	assert.Equal(t, 1, comp.Compare("zebra", "apple"))

	// Case sensitivity - "Apple" and "apple" should be different
	assert.NotEqual(t, 0, comp.Compare("Apple", "apple"))
}

func TestHistogramComparator_StringComparison_CaseInsensitive(t *testing.T) {
	histogram := &db.Histogram{
		DataType:      "string",
		CollationName: "utf8mb4_general_ci", // Case-insensitive
	}
	comp := NewHistogramComparator(histogram)

	// Case insensitive comparison
	assert.Equal(t, 0, comp.Compare("Hello", "hello"))
	assert.Equal(t, 0, comp.Compare("WORLD", "world"))

	// Still maintains order
	assert.Equal(t, -1, comp.Compare("apple", "Banana"))
}

func TestHistogramComparator_StringTruncation(t *testing.T) {
	histogram := &db.Histogram{
		DataType:      "string",
		CollationName: "utf8mb4_general_ci",
	}
	comp := NewHistogramComparator(histogram)

	// Strings that differ only after 42 characters should be considered equal
	// MaxStringCompareLength = 42
	base := "123456789012345678901234567890123456789012" // exactly 42 chars
	str1 := base + "AAAA"                                // 46 chars, differs after position 42
	str2 := base + "BBBB"                                // 46 chars, differs after position 42

	// Both should be truncated to 42 chars and be equal
	assert.Equal(t, 0, comp.Compare(str1, str2), "Strings differing only after 42 chars should be equal")

	// Strings that differ within 42 characters should not be equal
	base2 := "12345678901234567890123456789012345678901" // 41 chars
	str3 := base2 + "A"                                  // 42 chars
	str4 := base2 + "B"                                  // 42 chars
	assert.NotEqual(t, 0, comp.Compare(str3, str4), "Strings differing within 42 chars should not be equal")
}

func TestHistogramComparator_DatetimeComparison(t *testing.T) {
	histogram := &db.Histogram{
		DataType: "datetime",
	}
	comp := NewHistogramComparator(histogram)

	time1 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	time2 := time.Date(2024, 6, 15, 12, 0, 0, 0, time.UTC)
	time3 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	assert.Equal(t, -1, comp.Compare(time1, time2))
	assert.Equal(t, 0, comp.Compare(time1, time3))
	assert.Equal(t, 1, comp.Compare(time2, time1))

	// String datetime parsing
	assert.Equal(t, -1, comp.Compare("2024-01-01 00:00:00", "2024-06-15 12:00:00"))
}

func TestHistogramComparator_BinaryComparison(t *testing.T) {
	histogram := &db.Histogram{
		DataType: "binary",
	}
	comp := NewHistogramComparator(histogram)

	// Byte comparison
	bytes1 := []byte{0x00, 0x01, 0x02}
	bytes2 := []byte{0x00, 0x01, 0x03}
	bytes3 := []byte{0x00, 0x01, 0x02}

	assert.Equal(t, -1, comp.Compare(bytes1, bytes2))
	assert.Equal(t, 0, comp.Compare(bytes1, bytes3))
	assert.Equal(t, 1, comp.Compare(bytes2, bytes1))

	// Length difference
	bytes4 := []byte{0x00, 0x01}
	assert.Equal(t, 1, comp.Compare(bytes1, bytes4)) // longer > shorter with same prefix
}

func TestHistogramComparator_EstimatePosition_Numeric(t *testing.T) {
	histogram := &db.Histogram{
		DataType: "numeric",
	}
	comp := NewHistogramComparator(histogram)

	// Value at start
	pos := comp.EstimatePosition(0, 0, 100)
	assert.InDelta(t, 0.0, pos, 0.001)

	// Value at end
	pos = comp.EstimatePosition(100, 0, 100)
	assert.InDelta(t, 1.0, pos, 0.001)

	// Value in middle
	pos = comp.EstimatePosition(50, 0, 100)
	assert.InDelta(t, 0.5, pos, 0.001)

	// Value at 25%
	pos = comp.EstimatePosition(25, 0, 100)
	assert.InDelta(t, 0.25, pos, 0.001)
}

func TestHistogramComparator_EstimatePosition_String(t *testing.T) {
	histogram := &db.Histogram{
		DataType:      "string",
		CollationName: "utf8mb4_general_ci",
	}
	comp := NewHistogramComparator(histogram)

	// String position estimation
	// "b" should be roughly between "a" and "c"
	pos := comp.EstimatePosition("b", "a", "c")
	assert.True(t, pos > 0.3 && pos < 0.7, "Expected position around 0.5, got %f", pos)

	// "a" should be at start
	pos = comp.EstimatePosition("a", "a", "z")
	assert.InDelta(t, 0.0, pos, 0.1)

	// "z" should be at end
	pos = comp.EstimatePosition("z", "a", "z")
	assert.InDelta(t, 1.0, pos, 0.1)
}

func TestHistogramComparator_EstimatePosition_Datetime(t *testing.T) {
	histogram := &db.Histogram{
		DataType: "datetime",
	}
	comp := NewHistogramComparator(histogram)

	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2024, 12, 31, 23, 59, 59, 0, time.UTC)
	mid := time.Date(2024, 7, 1, 0, 0, 0, 0, time.UTC)

	pos := comp.EstimatePosition(mid, start, end)
	assert.True(t, pos > 0.45 && pos < 0.55, "Expected position around 0.5, got %f", pos)
}

func TestInferHistogramDataType(t *testing.T) {
	tests := []struct {
		mysqlType string
		expected  HistogramDataType
	}{
		{"int", DataTypeNumeric},
		{"INT", DataTypeNumeric},
		{"bigint", DataTypeNumeric},
		{"decimal(10,2)", DataTypeNumeric},
		{"float", DataTypeNumeric},
		{"double", DataTypeNumeric},

		{"varchar(255)", DataTypeString},
		{"char(10)", DataTypeString},
		{"text", DataTypeString},
		{"mediumtext", DataTypeString},
		{"enum('a','b')", DataTypeString},

		{"binary(16)", DataTypeBinary},
		{"varbinary(255)", DataTypeBinary},
		{"blob", DataTypeBinary},

		{"datetime", DataTypeDatetime},
		{"timestamp", DataTypeDatetime},
		{"date", DataTypeDatetime},
		{"time", DataTypeDatetime},
	}

	for _, tt := range tests {
		t.Run(tt.mysqlType, func(t *testing.T) {
			result := InferHistogramDataType(tt.mysqlType)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestHistogramComparator_NilHandling(t *testing.T) {
	histogram := &db.Histogram{
		DataType: "numeric",
	}
	comp := NewHistogramComparator(histogram)

	// nil comparisons
	assert.Equal(t, 0, comp.Compare(nil, nil))
	assert.Equal(t, -1, comp.Compare(nil, 1))
	assert.Equal(t, 1, comp.Compare(1, nil))
}

func TestHistogramComparator_ChineseCollation(t *testing.T) {
	histogram := &db.Histogram{
		DataType:      "string",
		CollationName: "utf8mb4_chinese_ci",
		CharsetName:   "utf8mb4",
	}
	comp := NewHistogramComparator(histogram)

	// Chinese character comparison
	// Should work even without perfect collation support
	assert.True(t, comp.Compare("啊", "把") != 0) // Different characters
	assert.Equal(t, 0, comp.Compare("中文", "中文"))
}

func TestNewHistogramComparatorFromType(t *testing.T) {
	// Test creating comparator directly from type info
	comp := NewHistogramComparatorFromType("string", "utf8mb4_general_ci", "utf8mb4")

	assert.True(t, comp.IsString())
	assert.False(t, comp.IsNumeric())
	assert.Equal(t, DataTypeString, comp.GetDataType())

	// Case insensitive comparison
	assert.Equal(t, 0, comp.Compare("Hello", "hello"))
}

func TestHistogramComparator_ValueInRange(t *testing.T) {
	histogram := &db.Histogram{
		DataType:      "string",
		CollationName: "utf8mb4_general_ci",
	}
	comp := NewHistogramComparator(histogram)

	// String range check
	assert.True(t, comp.ValueInRange("dog", "cat", "elephant"))
	assert.False(t, comp.ValueInRange("zebra", "cat", "elephant"))
	assert.True(t, comp.ValueInRange("cat", "cat", "elephant"))      // inclusive
	assert.True(t, comp.ValueInRange("elephant", "cat", "elephant")) // inclusive
}
