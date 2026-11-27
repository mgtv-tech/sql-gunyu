package cost

// comparator.go 实现了直方图值的类型感知比较器（HistogramComparator）。
// MySQL 的直方图统计信息包含不同数据类型的边界值，在计算选择性时需要正确比较这些值。
//
// 主要功能：
//   - 支持四种数据类型的比较：数值型、字符串型、日期时间型、二进制型
//   - 字符串比较支持 MySQL 的 collation（排序规则），包括大小写敏感/不敏感
//   - 遵循 MySQL 的行为：字符串比较只考虑前 42 个字符
//   - 提供值在范围内的位置估算，用于计算桶内选择性
//
// 使用示例：
//
//	comp := NewHistogramComparator(histogram)
//	if comp.LessThan(value, bucketMax) {
//	    // value 小于桶的上界
//	}
//	pos := comp.EstimatePosition(value, lower, upper) // 返回 0.0 ~ 1.0

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
)

// 直方图比较的数据类型分类
// MySQL 在 INFORMATION_SCHEMA.COLUMN_STATISTICS 中使用这些类型标识
type HistogramDataType string

const (
	DataTypeNumeric  HistogramDataType = "numeric"  // 数值类型：INT, DECIMAL, FLOAT, DOUBLE 等
	DataTypeString   HistogramDataType = "string"   // 字符串类型：CHAR, VARCHAR, TEXT, ENUM 等
	DataTypeDatetime HistogramDataType = "datetime" // 日期时间类型：DATE, DATETIME, TIMESTAMP 等
	DataTypeBinary   HistogramDataType = "binary"   // 二进制类型：BINARY, VARBINARY, BLOB 等
)

// MaxStringCompareLength 字符串比较时考虑的最大字符数
// MySQL 直方图在比较字符串时只使用前 42 个字符
const MaxStringCompareLength = 42

// MaxBinaryCompareLength 二进制比较时考虑的最大字节数
const MaxBinaryCompareLength = 42

// HistogramComparator 提供直方图值的类型感知比较功能
// 它封装了数据类型和排序规则信息，确保比较行为与 MySQL 一致
type HistogramComparator struct {
	dataType        HistogramDataType // 数据类型分类
	collationName   string            // MySQL collation 名称，如 utf8mb4_general_ci
	charsetName     string            // 字符集名称，如 utf8mb4
	collator        *collate.Collator // Go 的 collator，用于字符串比较
	caseInsensitive bool              // 是否大小写不敏感（由 collation 决定）
}

// NewHistogramComparator 根据直方图信息创建比较器
// histogram 为 nil 时返回默认的数值类型比较器
func NewHistogramComparator(histogram *db.Histogram) *HistogramComparator {
	if histogram == nil {
		return &HistogramComparator{
			dataType: DataTypeNumeric,
		}
	}

	dataType := HistogramDataType(histogram.DataType)
	if dataType == "" {
		dataType = DataTypeNumeric
	}

	comp := &HistogramComparator{
		dataType:      dataType,
		collationName: histogram.CollationName,
		charsetName:   histogram.CharsetName,
	}

	// Initialize collator for string types
	if dataType == DataTypeString {
		comp.collator, comp.caseInsensitive = createCollator(histogram.CollationName)
	}

	return comp
}

// NewHistogramComparatorFromType 根据单独的类型信息创建比较器
// 当没有完整的 Histogram 对象但知道列的类型信息时使用
func NewHistogramComparatorFromType(dataType, collationName, charsetName string) *HistogramComparator {
	dt := HistogramDataType(dataType)
	if dt == "" {
		dt = DataTypeNumeric
	}

	comp := &HistogramComparator{
		dataType:      dt,
		collationName: collationName,
		charsetName:   charsetName,
	}

	if dt == DataTypeString {
		comp.collator, comp.caseInsensitive = createCollator(collationName)
	}

	return comp
}

// Compare 根据直方图的数据类型和排序规则比较两个值
// 返回值：a < b 返回 -1，a == b 返回 0，a > b 返回 1
// nil 值被视为最小值
func (c *HistogramComparator) Compare(a, b any) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return -1
	}
	if b == nil {
		return 1
	}

	switch c.dataType {
	case DataTypeString:
		return c.compareStrings(a, b)
	case DataTypeBinary:
		return c.compareBinary(a, b)
	case DataTypeDatetime:
		return c.compareDatetime(a, b)
	default:
		return c.compareNumeric(a, b)
	}
}

// LessThan 判断 a < b
func (c *HistogramComparator) LT(a, b any) bool {
	return c.Compare(a, b) < 0
}

// LessThanOrEqual 判断 a <= b
func (c *HistogramComparator) LET(a, b any) bool {
	return c.Compare(a, b) <= 0
}

// GreaterThan 判断 a > b
func (c *HistogramComparator) GT(a, b any) bool {
	return c.Compare(a, b) > 0
}

// GreaterThanOrEqual 判断 a >= b
func (c *HistogramComparator) GET(a, b any) bool {
	return c.Compare(a, b) >= 0
}

// Equal 判断 a == b
func (c *HistogramComparator) Equal(a, b any) bool {
	return c.Compare(a, b) == 0
}

// ValueInRange 检查 value 是否在闭区间 [lower, upper] 内
func (c *HistogramComparator) ValueInRange(value, lower, upper any) bool {
	return c.GET(value, lower) && c.LET(value, upper)
}

// GetDataType 返回比较器的数据类型
func (c *HistogramComparator) GetDataType() HistogramDataType {
	return c.dataType
}

// IsNumeric 判断是否为数值类型
func (c *HistogramComparator) IsNumeric() bool {
	return c.dataType == DataTypeNumeric
}

// IsString 判断是否为字符串类型
func (c *HistogramComparator) IsString() bool {
	return c.dataType == DataTypeString
}

// compareStrings 使用 collation 支持比较两个字符串值
// 如果配置了 collator 则使用它，否则根据 collation 名称决定是否大小写敏感
func (c *HistogramComparator) compareStrings(a, b any) int {
	aStr := truncateString(toString(a), MaxStringCompareLength)
	bStr := truncateString(toString(b), MaxStringCompareLength)

	if c.collator != nil {
		return c.collator.CompareString(aStr, bStr)
	}

	// 回退：根据 collation 名称决定是否大小写敏感
	if c.caseInsensitive {
		aStr = strings.ToLower(aStr)
		bStr = strings.ToLower(bStr)
	}

	if aStr < bStr {
		return -1
	}
	if aStr > bStr {
		return 1
	}
	return 0
}

// compareBinary 按字节比较两个二进制值
func (c *HistogramComparator) compareBinary(a, b any) int {
	aBytes := truncateBytes(toBytes(a), MaxBinaryCompareLength)
	bBytes := truncateBytes(toBytes(b), MaxBinaryCompareLength)

	// 逐字节比较
	minLen := len(aBytes)
	if len(bBytes) < minLen {
		minLen = len(bBytes)
	}

	for i := 0; i < minLen; i++ {
		if aBytes[i] < bBytes[i] {
			return -1
		}
		if aBytes[i] > bBytes[i] {
			return 1
		}
	}

	if len(aBytes) < len(bBytes) {
		return -1
	}
	if len(aBytes) > len(bBytes) {
		return 1
	}
	return 0
}

// compareDatetime 比较两个日期时间值
func (c *HistogramComparator) compareDatetime(a, b any) int {
	aTime := toTime(a)
	bTime := toTime(b)

	if aTime.Before(bTime) {
		return -1
	}
	if aTime.After(bTime) {
		return 1
	}
	return 0
}

// compareNumeric 比较两个数值
// 如果转换失败则回退到字符串比较
func (c *HistogramComparator) compareNumeric(a, b any) int {
	aNum, aOk := toFloat64Safe(a)
	bNum, bOk := toFloat64Safe(b)

	if !aOk || !bOk {
		// 转换失败时回退到字符串比较
		return strings.Compare(toString(a), toString(b))
	}

	if aNum < bNum {
		return -1
	}
	if aNum > bNum {
		return 1
	}
	return 0
}

// EstimatePosition 估算值在区间 [lower, upper] 内的相对位置
// 返回 0.0 到 1.0 之间的值，用于计算直方图桶内的选择性
// 例如：EstimatePosition(50, 0, 100) 返回 0.5
func (c *HistogramComparator) EstimatePosition(value, lower, upper any) float64 {
	cmpLower := c.Compare(value, lower)
	cmpUpper := c.Compare(value, upper)

	if cmpLower <= 0 {
		return 0.0
	}
	if cmpUpper >= 0 {
		return 1.0
	}

	switch c.dataType {
	case DataTypeNumeric:
		return c.estimateNumericPosition(value, lower, upper)
	case DataTypeDatetime:
		return c.estimateDatetimePosition(value, lower, upper)
	case DataTypeString:
		return c.estimateStringPosition(value, lower, upper)
	default:
		// 对于二进制和未知类型，使用 0.5 作为默认估算
		return 0.5
	}
}

// estimateNumericPosition 估算数值在区间内的位置（线性插值）
func (c *HistogramComparator) estimateNumericPosition(value, lower, upper any) float64 {
	vNum, vOk := toFloat64Safe(value)
	lNum, lOk := toFloat64Safe(lower)
	uNum, uOk := toFloat64Safe(upper)

	if !vOk || !lOk || !uOk || uNum <= lNum {
		return 0.5
	}

	pos := (vNum - lNum) / (uNum - lNum)
	if pos < 0 {
		return 0.0
	}
	if pos > 1 {
		return 1.0
	}
	return pos
}

// estimateDatetimePosition 估算日期时间在区间内的位置（基于纳秒差值）
func (c *HistogramComparator) estimateDatetimePosition(value, lower, upper any) float64 {
	vTime := toTime(value)
	lTime := toTime(lower)
	uTime := toTime(upper)

	if !uTime.After(lTime) {
		return 0.5
	}

	totalRange := uTime.Sub(lTime).Nanoseconds()
	valueOffset := vTime.Sub(lTime).Nanoseconds()

	if totalRange == 0 {
		return 0.5
	}

	pos := float64(valueOffset) / float64(totalRange)
	if pos < 0 {
		return 0.0
	}
	if pos > 1 {
		return 1.0
	}
	return pos
}

// estimateStringPosition 估算字符串在区间内的位置
// 使用字典序近似，基于字符编码值计算
func (c *HistogramComparator) estimateStringPosition(value, lower, upper any) float64 {
	vStr := truncateString(toString(value), MaxStringCompareLength)
	lStr := truncateString(toString(lower), MaxStringCompareLength)
	uStr := truncateString(toString(upper), MaxStringCompareLength)

	if c.caseInsensitive {
		vStr = strings.ToLower(vStr)
		lStr = strings.ToLower(lStr)
		uStr = strings.ToLower(uStr)
	}

	// 将字符串转换为归一化数值进行位置估算
	vVal := stringToNormalizedValue(vStr)
	lVal := stringToNormalizedValue(lStr)
	uVal := stringToNormalizedValue(uStr)

	if uVal <= lVal {
		return 0.5
	}

	pos := (vVal - lVal) / (uVal - lVal)
	if pos < 0 {
		return 0.0
	}
	if pos > 1 {
		return 1.0
	}
	return pos
}

// stringToNormalizedValue 将字符串转换为归一化的浮点数值
// 用于位置估算。使用前 8 个字符创建数值表示。
// 算法：将每个字符的 Unicode 码点乘以递减的权重因子累加
// 例如："AB" -> A/65536 + B/65536^2
func stringToNormalizedValue(s string) float64 {
	if len(s) == 0 {
		return 0.0
	}

	var result float64
	multiplier := 1.0

	// 处理最多 8 个 rune 以支持 Unicode
	runeCount := 0
	for _, r := range s {
		if runeCount >= 8 {
			break
		}
		multiplier /= 65536.0 // 使用 65536 以更好地覆盖 Unicode 范围
		result += float64(r) * multiplier
		runeCount++
	}

	return result
}

// createCollator 根据 MySQL collation 名称创建 Go 的 collator
// 返回 collator 和是否大小写不敏感的标志
// MySQL collation 命名规则：charset_language_ci/cs（ci=case insensitive, cs=case sensitive）
func createCollator(collationName string) (*collate.Collator, bool) {
	if collationName == "" {
		return nil, false
	}

	collationName = strings.ToLower(collationName)
	caseInsensitive := strings.Contains(collationName, "_ci")

	// 将 MySQL collation 映射到 Go 的 language tag
	var tag language.Tag
	var opts []collate.Option

	switch {
	// UTF8MB4/UTF8 字符集
	case strings.HasPrefix(collationName, "utf8mb4_") || strings.HasPrefix(collationName, "utf8_"):
		tag = mapCollationToLanguage(collationName)
	// Latin1 字符集
	case strings.HasPrefix(collationName, "latin1_"):
		tag = language.English
	// GBK/GB2312 简体中文
	case strings.HasPrefix(collationName, "gbk_") || strings.HasPrefix(collationName, "gb2312_"):
		tag = language.Chinese
	// Big5 繁体中文
	case strings.HasPrefix(collationName, "big5_"):
		tag = language.TraditionalChinese
	// SJIS 日文
	case strings.HasPrefix(collationName, "sjis_") || strings.HasPrefix(collationName, "ujis_"):
		tag = language.Japanese
	// EUC-KR 韩文
	case strings.HasPrefix(collationName, "euckr_"):
		tag = language.Korean
	default:
		tag = language.Und // 未定义，使用默认值
	}

	// 添加大小写不敏感选项
	if caseInsensitive {
		opts = append(opts, collate.IgnoreCase)
	}

	// 检查重音符号不敏感选项
	if strings.Contains(collationName, "_ai") {
		opts = append(opts, collate.IgnoreDiacritics)
	}

	col := collate.New(tag, opts...)
	return col, caseInsensitive
}

// mapCollationToLanguage 将 MySQL UTF8 collation 名称映射到 Go 的 language tag
// 例如：utf8mb4_german2_ci -> German, utf8mb4_spanish_ci -> Spanish
func mapCollationToLanguage(collationName string) language.Tag {
	// 从 collation 名称中提取语言信息
	// 格式：charset_language_ci/cs
	parts := strings.Split(collationName, "_")
	if len(parts) < 2 {
		return language.Und
	}

	// 跳过字符集前缀（utf8mb4, utf8）
	langPart := parts[1]

	switch langPart {
	case "general", "unicode", "bin":
		return language.Und // 通用排序规则
	case "german1", "german2":
		return language.German
	case "spanish", "spanish2":
		return language.Spanish
	case "french":
		return language.French
	case "swedish":
		return language.Swedish
	case "danish":
		return language.Danish
	case "polish":
		return language.Polish
	case "czech":
		return language.Czech
	case "hungarian":
		return language.Hungarian
	case "turkish":
		return language.Turkish
	case "romanian":
		return language.Romanian
	case "russian":
		return language.Russian
	case "ukrainian":
		return language.Ukrainian
	case "japanese":
		return language.Japanese
	case "chinese":
		return language.Chinese
	case "korean":
		return language.Korean
	case "vietnamese":
		return language.Vietnamese
	default:
		// 尝试解析为语言代码
		if tag, err := language.Parse(langPart); err == nil {
			return tag
		}
		return language.Und
	}
}

// ============================================================================
// 辅助函数 - 类型转换
// ============================================================================

// toString 将任意值转换为字符串
func toString(v any) string {
	if v == nil {
		return ""
	}
	switch val := v.(type) {
	case string:
		return val
	case []byte:
		return string(val)
	case fmt.Stringer:
		return val.String()
	default:
		return fmt.Sprintf("%v", v)
	}
}

// toBytes 将任意值转换为字节切片
func toBytes(v any) []byte {
	if v == nil {
		return nil
	}
	switch val := v.(type) {
	case []byte:
		return val
	case string:
		return []byte(val)
	default:
		return []byte(fmt.Sprintf("%v", v))
	}
}

// toFloat64Safe 安全地将任意值转换为 float64
// 返回转换后的值和是否成功的标志
// 支持所有整数类型、浮点类型、字符串和字节切片
func toFloat64Safe(v any) (float64, bool) {
	if v == nil {
		return 0, false
	}

	switch val := v.(type) {
	case int:
		return float64(val), true
	case int8:
		return float64(val), true
	case int16:
		return float64(val), true
	case int32:
		return float64(val), true
	case int64:
		return float64(val), true
	case uint:
		return float64(val), true
	case uint8:
		return float64(val), true
	case uint16:
		return float64(val), true
	case uint32:
		return float64(val), true
	case uint64:
		return float64(val), true
	case float32:
		return float64(val), true
	case float64:
		return val, true
	case string:
		if f, err := strconv.ParseFloat(val, 64); err == nil {
			return f, true
		}
		return 0, false
	case []byte:
		if f, err := strconv.ParseFloat(string(val), 64); err == nil {
			return f, true
		}
		return 0, false
	default:
		// 尝试使用反射处理其他数值类型
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return float64(rv.Int()), true
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return float64(rv.Uint()), true
		case reflect.Float32, reflect.Float64:
			return rv.Float(), true
		}
		return 0, false
	}
}

// toTime 将任意值转换为 time.Time
// 支持 time.Time、*time.Time、MySQL 日期时间格式字符串、Unix 时间戳
func toTime(v any) time.Time {
	if v == nil {
		return time.Time{}
	}

	switch val := v.(type) {
	case time.Time:
		return val
	case *time.Time:
		if val != nil {
			return *val
		}
		return time.Time{}
	case string:
		// 尝试常见的 MySQL 日期时间格式
		formats := []string{
			"2006-01-02 15:04:05",
			"2006-01-02 15:04:05.000000",
			"2006-01-02",
			"15:04:05",
			time.RFC3339,
		}
		for _, format := range formats {
			if t, err := time.Parse(format, val); err == nil {
				return t
			}
		}
	case int64:
		// Unix 时间戳
		return time.Unix(val, 0)
	}

	return time.Time{}
}

// truncateString 按字符数（非字节数）截断字符串
// 正确处理多字节 Unicode 字符
func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}

	// 按 rune 计数截断，而非字节计数
	runeCount := 0
	for i := range s {
		if runeCount >= maxLen {
			return s[:i]
		}
		runeCount++
	}
	return s
}

// truncateBytes 按字节数截断字节切片
func truncateBytes(b []byte, maxLen int) []byte {
	if len(b) <= maxLen {
		return b
	}
	return b[:maxLen]
}

// ============================================================================
// 类型推断函数
// ============================================================================

// InferHistogramDataType 从 MySQL 列类型推断直方图数据类型
// 用于在没有直方图元数据时确定比较策略
func InferHistogramDataType(mysqlType string) HistogramDataType {
	mysqlType = strings.ToLower(mysqlType)

	switch {
	// 整数和浮点类型
	case strings.HasPrefix(mysqlType, "tinyint"),
		strings.HasPrefix(mysqlType, "smallint"),
		strings.HasPrefix(mysqlType, "mediumint"),
		strings.HasPrefix(mysqlType, "int"),
		strings.HasPrefix(mysqlType, "bigint"),
		strings.HasPrefix(mysqlType, "decimal"),
		strings.HasPrefix(mysqlType, "numeric"),
		strings.HasPrefix(mysqlType, "float"),
		strings.HasPrefix(mysqlType, "double"),
		strings.HasPrefix(mysqlType, "real"),
		mysqlType == "bit":
		return DataTypeNumeric

	// 字符串类型
	case strings.HasPrefix(mysqlType, "char"),
		strings.HasPrefix(mysqlType, "varchar"),
		strings.HasPrefix(mysqlType, "tinytext"),
		strings.HasPrefix(mysqlType, "text"),
		strings.HasPrefix(mysqlType, "mediumtext"),
		strings.HasPrefix(mysqlType, "longtext"),
		strings.HasPrefix(mysqlType, "enum"),
		strings.HasPrefix(mysqlType, "set"):
		return DataTypeString

	// 二进制类型
	case strings.HasPrefix(mysqlType, "binary"),
		strings.HasPrefix(mysqlType, "varbinary"),
		strings.HasPrefix(mysqlType, "tinyblob"),
		strings.HasPrefix(mysqlType, "blob"),
		strings.HasPrefix(mysqlType, "mediumblob"),
		strings.HasPrefix(mysqlType, "longblob"):
		return DataTypeBinary

	// 日期时间类型
	case strings.HasPrefix(mysqlType, "date"),
		strings.HasPrefix(mysqlType, "datetime"),
		strings.HasPrefix(mysqlType, "timestamp"),
		strings.HasPrefix(mysqlType, "time"),
		strings.HasPrefix(mysqlType, "year"):
		return DataTypeDatetime

	// JSON 类型 - 作为字符串处理
	case mysqlType == "json":
		return DataTypeString

	default:
		return DataTypeNumeric
	}
}

// IsStringType 检查 MySQL 类型是否为字符串类型
func IsStringType(mysqlType string) bool {
	return InferHistogramDataType(mysqlType) == DataTypeString
}

// IsBinaryType 检查 MySQL 类型是否为二进制类型
func IsBinaryType(mysqlType string) bool {
	return InferHistogramDataType(mysqlType) == DataTypeBinary
}

// IsDatetimeType 检查 MySQL 类型是否为日期时间类型
func IsDatetimeType(mysqlType string) bool {
	return InferHistogramDataType(mysqlType) == DataTypeDatetime
}

// IsNumericType 检查 MySQL 类型是否为数值类型
func IsNumericType(mysqlType string) bool {
	return InferHistogramDataType(mysqlType) == DataTypeNumeric
}
