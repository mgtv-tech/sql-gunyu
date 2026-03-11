package parser

import (
	"math"
	"strconv"
)

// Kind constants for Datum.
const (
	KindNull          byte = 0
	KindInt64         byte = 1
	KindUint64        byte = 2
	KindFloat32       byte = 3
	KindFloat64       byte = 4
	KindString        byte = 5
	KindBytes         byte = 6
	KindBinaryLiteral byte = 7
	KindMysqlDecimal  byte = 8
	KindMysqlDuration byte = 9
	KindMysqlEnum     byte = 10
	KindMysqlBit      byte = 11
	KindMysqlSet      byte = 12
	KindMysqlTime     byte = 13
	KindInterface     byte = 14
	KindMinNotNull    byte = 15
	KindMaxValue      byte = 16
	KindRaw           byte = 17
	KindMysqlJSON     byte = 18
)

// Datum is a data box holds a basic value in SQL.
// Similar to TiDB's types.Datum.
type Datum struct {
	k byte    // datum kind
	i int64   // holds int64, uint64, float64 (bit pattern)
	b []byte  // string or []byte values
	x any     // other types (decimal, time, etc.)
}

// Kind returns the kind of datum.
func (d *Datum) Kind() byte {
	return d.k
}

// SetKind sets the kind of datum.
func (d *Datum) SetKind(k byte) {
	d.k = k
}

// IsNull checks if datum is null.
func (d *Datum) IsNull() bool {
	return d.k == KindNull
}

// SetNull sets datum to null.
func (d *Datum) SetNull() {
	d.k = KindNull
	d.i = 0
	d.b = nil
	d.x = nil
}

// GetInt64 gets int64 value.
func (d *Datum) GetInt64() int64 {
	return d.i
}

// SetInt64 sets int64 value.
func (d *Datum) SetInt64(i int64) {
	d.k = KindInt64
	d.i = i
}

// GetUint64 gets uint64 value.
func (d *Datum) GetUint64() uint64 {
	return uint64(d.i)
}

// SetUint64 sets uint64 value.
func (d *Datum) SetUint64(u uint64) {
	d.k = KindUint64
	d.i = int64(u)
}

// GetFloat64 gets float64 value.
func (d *Datum) GetFloat64() float64 {
	return math.Float64frombits(uint64(d.i))
}

// SetFloat64 sets float64 value.
func (d *Datum) SetFloat64(f float64) {
	d.k = KindFloat64
	d.i = int64(math.Float64bits(f))
}

// GetFloat32 gets float32 value.
func (d *Datum) GetFloat32() float32 {
	return math.Float32frombits(uint32(d.i))
}

// SetFloat32 sets float32 value.
func (d *Datum) SetFloat32(f float32) {
	d.k = KindFloat32
	d.i = int64(math.Float32bits(f))
}

// GetString gets string value.
func (d *Datum) GetString() string {
	return string(d.b)
}

// SetString sets string value.
func (d *Datum) SetString(s string) {
	d.k = KindString
	d.b = []byte(s)
}

// GetBytes gets []byte value.
func (d *Datum) GetBytes() []byte {
	return d.b
}

// SetBytes sets []byte value.
func (d *Datum) SetBytes(b []byte) {
	d.k = KindBytes
	d.b = b
}

// SetBytesAsString sets []byte value but kind as string.
func (d *Datum) SetBytesAsString(b []byte) {
	d.k = KindString
	d.b = b
}

// GetInterface gets interface{} value.
func (d *Datum) GetInterface() any {
	return d.x
}

// SetInterface sets interface{} value.
func (d *Datum) SetInterface(x any) {
	d.k = KindInterface
	d.x = x
}

// GetValue returns the value based on the kind.
func (d *Datum) GetValue() any {
	switch d.k {
	case KindNull:
		return nil
	case KindInt64:
		return d.GetInt64()
	case KindUint64:
		return d.GetUint64()
	case KindFloat32:
		return d.GetFloat32()
	case KindFloat64:
		return d.GetFloat64()
	case KindString:
		return d.GetString()
	case KindBytes, KindBinaryLiteral:
		return d.GetBytes()
	default:
		return d.x
	}
}

// SetValue sets the value and auto-determines the kind.
func (d *Datum) SetValue(val any) {
	switch v := val.(type) {
	case nil:
		d.SetNull()
	case bool:
		if v {
			d.SetInt64(1)
		} else {
			d.SetInt64(0)
		}
	case int:
		d.SetInt64(int64(v))
	case int8:
		d.SetInt64(int64(v))
	case int16:
		d.SetInt64(int64(v))
	case int32:
		d.SetInt64(int64(v))
	case int64:
		d.SetInt64(v)
	case uint:
		d.SetUint64(uint64(v))
	case uint8:
		d.SetUint64(uint64(v))
	case uint16:
		d.SetUint64(uint64(v))
	case uint32:
		d.SetUint64(uint64(v))
	case uint64:
		d.SetUint64(v)
	case float32:
		d.SetFloat32(v)
	case float64:
		d.SetFloat64(v)
	case string:
		d.SetString(v)
	case []byte:
		d.SetBytes(v)
	default:
		d.SetInterface(v)
	}
}

// Clone creates a copy of datum.
func (d *Datum) Clone() *Datum {
	ret := &Datum{
		k: d.k,
		i: d.i,
		x: d.x,
	}
	if d.b != nil {
		ret.b = make([]byte, len(d.b))
		copy(ret.b, d.b)
	}
	return ret
}

// Copy copies datum to target.
func (d *Datum) Copy(dst *Datum) {
	dst.k = d.k
	dst.i = d.i
	dst.x = d.x
	if d.b != nil {
		dst.b = make([]byte, len(d.b))
		copy(dst.b, d.b)
	} else {
		dst.b = nil
	}
}

// String returns string representation for debugging.
func (d *Datum) String() string {
	switch d.k {
	case KindNull:
		return "NULL"
	case KindInt64:
		return strconv.FormatInt(d.i, 10)
	case KindUint64:
		return strconv.FormatUint(uint64(d.i), 10)
	case KindFloat32:
		return strconv.FormatFloat(float64(d.GetFloat32()), 'g', -1, 32)
	case KindFloat64:
		return strconv.FormatFloat(d.GetFloat64(), 'g', -1, 64)
	case KindString:
		return d.GetString()
	case KindBytes, KindBinaryLiteral:
		return string(d.b)
	default:
		return "<interface>"
	}
}

// NewDatum creates a Datum from value.
func NewDatum(val any) Datum {
	var d Datum
	d.SetValue(val)
	return d
}

// FieldType represents field type information.
type FieldType struct {
	Tp      byte
	Flag    uint
	Flen    int
	Decimal int
	Charset string
	Collate string
	Elems   []string
}

// CIStr is case insensitive string.
type CIStr struct {
	O string // Original string.
	L string // Lower case string.
}

// NewCIStr creates a new CIStr.
func NewCIStr(s string) CIStr {
	return CIStr{O: s, L: toLower(s)}
}

// String returns the Original string.
func (cis CIStr) String() string {
	return cis.O
}

func toLower(s string) string {
	b := make([]byte, len(s))
	for i := range s {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b[i] = c
	}
	return string(b)
}

// MySQL type information.
const (
	TypeUnspecified byte = 0
	TypeTiny        byte = 1
	TypeShort       byte = 2
	TypeLong        byte = 3
	TypeFloat       byte = 4
	TypeDouble      byte = 5
	TypeNull        byte = 6
	TypeTimestamp   byte = 7
	TypeLonglong    byte = 8
	TypeInt24       byte = 9
	TypeDate        byte = 10
	TypeDuration    byte = 11
	TypeDatetime    byte = 12
	TypeYear        byte = 13
	TypeNewDate     byte = 14
	TypeVarchar     byte = 15
	TypeBit         byte = 16
	TypeJSON        byte = 245
	TypeNewDecimal  byte = 246
	TypeEnum        byte = 247
	TypeSet         byte = 248
	TypeTinyBlob    byte = 249
	TypeMediumBlob  byte = 250
	TypeLongBlob    byte = 251
	TypeBlob        byte = 252
	TypeVarString   byte = 253
	TypeString      byte = 254
	TypeGeometry    byte = 255
)

// Flag information.
const (
	NotNullFlag        uint = 1 << 0
	PriKeyFlag         uint = 1 << 1
	UniqueKeyFlag      uint = 1 << 2
	MultipleKeyFlag    uint = 1 << 3
	BlobFlag           uint = 1 << 4
	UnsignedFlag       uint = 1 << 5
	ZerofillFlag       uint = 1 << 6
	BinaryFlag         uint = 1 << 7
	EnumFlag           uint = 1 << 8
	AutoIncrementFlag  uint = 1 << 9
	TimestampFlag      uint = 1 << 10
	SetFlag            uint = 1 << 11
	NoDefaultValueFlag uint = 1 << 12
	OnUpdateNowFlag    uint = 1 << 13
	NumFlag            uint = 1 << 14
	PartKeyFlag        uint = 1 << 15
	GroupFlag          uint = 1 << 16
	UniqueFlag         uint = 1 << 17
	BinCmpFlag         uint = 1 << 18
)

// TimeUnitType is the type for time unit.
type TimeUnitType int

// TimeUnit constants.
const (
	TimeUnitInvalid TimeUnitType = iota
	TimeUnitMicrosecond
	TimeUnitSecond
	TimeUnitMinute
	TimeUnitHour
	TimeUnitDay
	TimeUnitWeek
	TimeUnitMonth
	TimeUnitQuarter
	TimeUnitYear
	TimeUnitSecondMicrosecond
	TimeUnitMinuteMicrosecond
	TimeUnitMinuteSecond
	TimeUnitHourMicrosecond
	TimeUnitHourSecond
	TimeUnitHourMinute
	TimeUnitDayMicrosecond
	TimeUnitDaySecond
	TimeUnitDayMinute
	TimeUnitDayHour
	TimeUnitYearMonth
)

// String returns the string representation of TimeUnitType.
func (t TimeUnitType) String() string {
	switch t {
	case TimeUnitMicrosecond:
		return "MICROSECOND"
	case TimeUnitSecond:
		return "SECOND"
	case TimeUnitMinute:
		return "MINUTE"
	case TimeUnitHour:
		return "HOUR"
	case TimeUnitDay:
		return "DAY"
	case TimeUnitWeek:
		return "WEEK"
	case TimeUnitMonth:
		return "MONTH"
	case TimeUnitQuarter:
		return "QUARTER"
	case TimeUnitYear:
		return "YEAR"
	case TimeUnitSecondMicrosecond:
		return "SECOND_MICROSECOND"
	case TimeUnitMinuteMicrosecond:
		return "MINUTE_MICROSECOND"
	case TimeUnitMinuteSecond:
		return "MINUTE_SECOND"
	case TimeUnitHourMicrosecond:
		return "HOUR_MICROSECOND"
	case TimeUnitHourSecond:
		return "HOUR_SECOND"
	case TimeUnitHourMinute:
		return "HOUR_MINUTE"
	case TimeUnitDayMicrosecond:
		return "DAY_MICROSECOND"
	case TimeUnitDaySecond:
		return "DAY_SECOND"
	case TimeUnitDayMinute:
		return "DAY_MINUTE"
	case TimeUnitDayHour:
		return "DAY_HOUR"
	case TimeUnitYearMonth:
		return "YEAR_MONTH"
	default:
		return ""
	}
}

// GetFormatSelectorType is the type for get_format function selector.
type GetFormatSelectorType int

// GetFormatSelector constants.
const (
	GetFormatSelectorDate GetFormatSelectorType = iota + 1
	GetFormatSelectorTime
	GetFormatSelectorDatetime
	GetFormatSelectorTimestamp
)

// String returns the string representation of GetFormatSelectorType.
func (g GetFormatSelectorType) String() string {
	switch g {
	case GetFormatSelectorDate:
		return "DATE"
	case GetFormatSelectorTime:
		return "TIME"
	case GetFormatSelectorDatetime:
		return "DATETIME"
	case GetFormatSelectorTimestamp:
		return "TIMESTAMP"
	default:
		return ""
	}
}

// TrimDirectionType is the type for trim direction.
type TrimDirectionType int

// TrimDirection constants.
const (
	TrimBothDefault TrimDirectionType = iota
	TrimBoth
	TrimLeading
	TrimTrailing
)

// String returns the string representation of TrimDirectionType.
func (t TrimDirectionType) String() string {
	switch t {
	case TrimBoth, TrimBothDefault:
		return "BOTH"
	case TrimLeading:
		return "LEADING"
	case TrimTrailing:
		return "TRAILING"
	default:
		return ""
	}
}

// DateArithType is the type for date arithmetic operations.
type DateArithType int

// DateArith constants.
const (
	DateArithAdd DateArithType = iota + 1
	DateArithSub
)

// FulltextSearchModifier is the type for fulltext search modifier.
type FulltextSearchModifier int

// FulltextSearchModifier constants.
const (
	FulltextSearchModifierNaturalLanguageMode FulltextSearchModifier = iota
	FulltextSearchModifierBooleanMode
	FulltextSearchModifierNaturalLanguageModeWithQueryExpansion
	FulltextSearchModifierWithQueryExpansion
)

// IsBooleanMode returns true if the modifier is boolean mode.
func (m FulltextSearchModifier) IsBooleanMode() bool {
	return m == FulltextSearchModifierBooleanMode
}

// WithQueryExpansion returns true if the modifier contains query expansion.
func (m FulltextSearchModifier) WithQueryExpansion() bool {
	return m == FulltextSearchModifierNaturalLanguageModeWithQueryExpansion ||
		m == FulltextSearchModifierWithQueryExpansion
}
