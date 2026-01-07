package parser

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
