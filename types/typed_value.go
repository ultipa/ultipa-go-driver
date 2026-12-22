package types

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"time"
)

// TypedValue represents a typed value that can be sent over the wire.
type TypedValue struct {
	Type   PropertyType
	Data   []byte
	IsNull bool
	// CachedGo holds a pre-decoded Go value populated by FromGo. When
	// non-nil, ToGo returns it directly instead of decoding Data. Used
	// by SDK paths that synthesize TypedValues from non-wire sources
	// (e.g. DeleteEdges reshaping 5 raw columns into a single EDGE
	// column).
	CachedGo interface{}
	// wideCounts records whether this value came from a GqlResponse with
	// wide_counts=true (4-byte uint32 LE counts and string lengths across
	// the entire value tree). Unexported so callers do not set it by hand.
	wideCounts bool
}

// SetWideCounts configures whether binary composite decoding reads 4-byte
// uint32 LE counts and string lengths instead of legacy 2-byte uint16 LE.
func (tv *TypedValue) SetWideCounts(wide bool) {
	tv.wideCounts = wide
}

// WideCounts reports whether this TypedValue uses 4-byte wide counts.
func (tv *TypedValue) WideCounts() bool {
	return tv.wideCounts
}

// FromGo wraps a pre-decoded Go value with a declared PropertyType.
// ToGo returns the value directly, bypassing binary decode.
func FromGo(t PropertyType, v interface{}) *TypedValue {
	if v == nil {
		return &TypedValue{Type: PropertyTypeNull, IsNull: true}
	}
	return &TypedValue{Type: t, CachedGo: v}
}

// NewTypedValue creates a TypedValue from a Go value.
func NewTypedValue(v interface{}) (*TypedValue, error) {
	if v == nil {
		return &TypedValue{Type: PropertyTypeNull, IsNull: true}, nil
	}

	switch val := v.(type) {
	case *TypedValue:
		if val == nil {
			return &TypedValue{Type: PropertyTypeNull, IsNull: true}, nil
		}
		return val, nil

	case TypedValue:
		return &val, nil

	case bool:
		data := make([]byte, 1)
		if val {
			data[0] = 1
		}
		return &TypedValue{Type: PropertyTypeBool, Data: data}, nil

	case int32:
		data := make([]byte, 4)
		binary.LittleEndian.PutUint32(data, uint32(val))
		return &TypedValue{Type: PropertyTypeInt32, Data: data}, nil

	case uint32:
		data := make([]byte, 4)
		binary.LittleEndian.PutUint32(data, val)
		return &TypedValue{Type: PropertyTypeUint32, Data: data}, nil

	case int64:
		data := make([]byte, 8)
		binary.LittleEndian.PutUint64(data, uint64(val))
		return &TypedValue{Type: PropertyTypeInt64, Data: data}, nil

	case int:
		data := make([]byte, 8)
		binary.LittleEndian.PutUint64(data, uint64(val))
		return &TypedValue{Type: PropertyTypeInt64, Data: data}, nil

	case uint64:
		data := make([]byte, 8)
		binary.LittleEndian.PutUint64(data, val)
		return &TypedValue{Type: PropertyTypeUint64, Data: data}, nil

	case float32:
		data := make([]byte, 4)
		binary.LittleEndian.PutUint32(data, math.Float32bits(val))
		return &TypedValue{Type: PropertyTypeFloat, Data: data}, nil

	case float64:
		data := make([]byte, 8)
		binary.LittleEndian.PutUint64(data, math.Float64bits(val))
		return &TypedValue{Type: PropertyTypeDouble, Data: data}, nil

	case string:
		return &TypedValue{Type: PropertyTypeString, Data: []byte(val)}, nil

	case []byte:
		return &TypedValue{Type: PropertyTypeBlob, Data: val}, nil

	case time.Time:
		// TIMESTAMP: 12-byte format [int64 unix seconds (8B LE)] + [uint32 nanoseconds (4B LE)]
		t := val.UTC()
		data := make([]byte, 12)
		binary.LittleEndian.PutUint64(data[0:8], uint64(t.Unix()))
		binary.LittleEndian.PutUint32(data[8:12], uint32(t.Nanosecond()))
		return &TypedValue{Type: PropertyTypeTimestamp, Data: data}, nil

	case Datetime:
		// DATETIME (deprecated): same as LOCAL_DATETIME, 11-byte structured format
		t := val.Time
		data := make([]byte, 11)
		// year is signed int16 so BCE years (e.g. -44) round-trip.
		binary.LittleEndian.PutUint16(data[0:2], uint16(int16(t.Year())))
		data[2] = uint8(t.Month())
		data[3] = uint8(t.Day())
		data[4] = uint8(t.Hour())
		data[5] = uint8(t.Minute())
		data[6] = uint8(t.Second())
		binary.LittleEndian.PutUint32(data[7:11], uint32(t.Nanosecond()))
		return &TypedValue{Type: PropertyTypeDatetime, Data: data}, nil

	case []interface{}:
		// For lists, we encode each element and concatenate
		return encodeList(val)

	case map[string]interface{}:
		return encodeMap(val)

	case Point:
		data := make([]byte, 20)
		binary.LittleEndian.PutUint64(data[0:8], math.Float64bits(val.Longitude))
		binary.LittleEndian.PutUint64(data[8:16], math.Float64bits(val.Latitude))
		srid := val.SRID
		if srid == 0 {
			srid = DefaultPoint2DSRID
		}
		binary.LittleEndian.PutUint32(data[16:20], uint32(srid))
		return &TypedValue{Type: PropertyTypePoint, Data: data}, nil

	case GqldbDate:
		// 4 bytes: year (signed int16) + month + day. Server's parameter
		// converter strictly requires exactly 4 bytes; the previous 8-byte
		// padded form was rejected on the $-parameter path.
		data := make([]byte, 4)
		binary.LittleEndian.PutUint16(data[0:2], uint16(val.Year))
		data[2] = val.Month
		data[3] = val.Day
		return &TypedValue{Type: PropertyTypeDate, Data: data}, nil

	case Point3D:
		data := make([]byte, 28)
		binary.LittleEndian.PutUint64(data[0:8], math.Float64bits(val.X))
		binary.LittleEndian.PutUint64(data[8:16], math.Float64bits(val.Y))
		binary.LittleEndian.PutUint64(data[16:24], math.Float64bits(val.Z))
		srid := val.SRID
		if srid == 0 {
			srid = DefaultPoint3DSRID
		}
		binary.LittleEndian.PutUint32(data[24:28], uint32(srid))
		return &TypedValue{Type: PropertyTypePoint3D, Data: data}, nil

	case Decimal:
		return &TypedValue{Type: PropertyTypeDecimal, Data: []byte(val.Value)}, nil

	case *big.Float:
		if val == nil {
			return &TypedValue{Type: PropertyTypeNull, IsNull: true}, nil
		}
		// *big.Float maps to the high-precision DECIMAL type, not a lossy
		// float64. Text('f', -1) emits the shortest plain (non-scientific)
		// decimal that round-trips. Go's stdlib has no native decimal type, so
		// big.Float is the closest analog — construct it from a string for exact
		// arbitrary-precision decimals. Mirrors the other SDKs' native-decimal
		// -> GqldbDecimal mapping.
		return &TypedValue{Type: PropertyTypeDecimal, Data: []byte(val.Text('f', -1))}, nil

	case LocalDateTime:
		// LOCAL_DATETIME: 11-byte structured format [year:2][month:1][day:1][hour:1][min:1][sec:1][nanos:4]
		t := val.Time
		data := make([]byte, 11)
		// year is signed int16 so BCE years (e.g. -44) round-trip.
		binary.LittleEndian.PutUint16(data[0:2], uint16(int16(t.Year())))
		data[2] = uint8(t.Month())
		data[3] = uint8(t.Day())
		data[4] = uint8(t.Hour())
		data[5] = uint8(t.Minute())
		data[6] = uint8(t.Second())
		binary.LittleEndian.PutUint32(data[7:11], uint32(t.Nanosecond()))
		return &TypedValue{Type: PropertyTypeLocalDatetime, Data: data}, nil

	case ZonedDateTime:
		// ZONED_DATETIME: 13-byte structured format [year:2][month:1][day:1][hour:1][min:1][sec:1][nanos:4][offset_min:2]
		t := val.Time
		data := make([]byte, 13)
		// year is signed int16 so BCE years (e.g. -44) round-trip.
		binary.LittleEndian.PutUint16(data[0:2], uint16(int16(t.Year())))
		data[2] = uint8(t.Month())
		data[3] = uint8(t.Day())
		data[4] = uint8(t.Hour())
		data[5] = uint8(t.Minute())
		data[6] = uint8(t.Second())
		binary.LittleEndian.PutUint32(data[7:11], uint32(t.Nanosecond()))
		binary.LittleEndian.PutUint16(data[11:13], uint16(val.OffsetMinutes))
		return &TypedValue{Type: PropertyTypeZonedDatetime, Data: data}, nil

	case LocalTime:
		data := make([]byte, 8)
		data[0] = val.Hour
		data[1] = val.Minute
		data[2] = val.Second
		// byte 3 is padding
		binary.LittleEndian.PutUint32(data[4:8], val.Nanosecond)
		return &TypedValue{Type: PropertyTypeLocalTime, Data: data}, nil

	case ZonedTime:
		data := make([]byte, 10)
		data[0] = val.Hour
		data[1] = val.Minute
		data[2] = val.Second
		// byte 3 is padding
		binary.LittleEndian.PutUint32(data[4:8], val.Nanosecond)
		binary.LittleEndian.PutUint16(data[8:10], uint16(val.OffsetMinutes))
		return &TypedValue{Type: PropertyTypeZonedTime, Data: data}, nil

	case YearToMonth:
		data := make([]byte, 4)
		binary.LittleEndian.PutUint32(data, uint32(val.Months))
		return &TypedValue{Type: PropertyTypeYearToMonth, Data: data}, nil

	case DayToSecond:
		data := make([]byte, 12)
		binary.LittleEndian.PutUint64(data[0:8], uint64(val.Seconds))
		binary.LittleEndian.PutUint32(data[8:12], uint32(val.Nanoseconds))
		return &TypedValue{Type: PropertyTypeDayToSecond, Data: data}, nil

	case Vector:
		data := make([]byte, 4+4*len(val.Values))
		binary.LittleEndian.PutUint32(data[0:4], uint32(len(val.Values)))
		for i, v := range val.Values {
			binary.LittleEndian.PutUint32(data[4+i*4:8+i*4], math.Float32bits(v))
		}
		return &TypedValue{Type: PropertyTypeVector, Data: data}, nil

	case Record:
		tv, err := encodeMap(map[string]interface{}(val))
		if err != nil {
			return nil, err
		}
		tv.Type = PropertyTypeRecord
		return tv, nil

	case Set:
		return encodeSet(val)

	default:
		return nil, fmt.Errorf("unsupported type: %T", v)
	}
}

// ToGo converts a TypedValue to a Go value.
func (tv *TypedValue) ToGo() (interface{}, error) {
	if tv.IsNull {
		return nil, nil
	}
	if tv.CachedGo != nil {
		return tv.CachedGo, nil
	}

	switch tv.Type {
	case PropertyTypeNull:
		return nil, nil

	case PropertyTypeBool:
		if len(tv.Data) < 1 {
			return false, nil
		}
		return tv.Data[0] != 0, nil

	case PropertyTypeInt32:
		if len(tv.Data) < 4 {
			return int32(0), nil
		}
		return int32(binary.LittleEndian.Uint32(tv.Data)), nil

	case PropertyTypeUint32:
		if len(tv.Data) < 4 {
			return uint32(0), nil
		}
		return binary.LittleEndian.Uint32(tv.Data), nil

	case PropertyTypeInt64:
		if len(tv.Data) < 8 {
			return int64(0), nil
		}
		return int64(binary.LittleEndian.Uint64(tv.Data)), nil

	case PropertyTypeUint64:
		if len(tv.Data) < 8 {
			return uint64(0), nil
		}
		return binary.LittleEndian.Uint64(tv.Data), nil

	case PropertyTypeFloat:
		if len(tv.Data) < 4 {
			return float32(0), nil
		}
		return math.Float32frombits(binary.LittleEndian.Uint32(tv.Data)), nil

	case PropertyTypeDouble:
		if len(tv.Data) < 8 {
			return float64(0), nil
		}
		return math.Float64frombits(binary.LittleEndian.Uint64(tv.Data)), nil

	case PropertyTypeString, PropertyTypeText:
		return string(tv.Data), nil

	case PropertyTypeBlob:
		if tv.Data == nil {
			return []byte{}, nil
		}
		return tv.Data, nil

	case PropertyTypeTimestamp:
		if len(tv.Data) < 4 {
			return time.Time{}, nil
		}
		// 12-byte format: [int64 unix seconds (8B LE)] + [uint32 nanoseconds (4B LE)]
		if len(tv.Data) >= 12 {
			secs := int64(binary.LittleEndian.Uint64(tv.Data[0:8]))
			nanos := int64(binary.LittleEndian.Uint32(tv.Data[8:12]))
			return time.Unix(secs, nanos).UTC(), nil
		}
		return time.Time{}, nil

	case PropertyTypeDate:
		if len(tv.Data) < 4 {
			return GqldbDate{}, nil
		}
		return GqldbDate{
			// year is signed int16; int16 cast restores the sign.
			Year:  int16(binary.LittleEndian.Uint16(tv.Data[0:2])),
			Month: tv.Data[2],
			Day:   tv.Data[3],
		}, nil

	case PropertyTypeList:
		return decodeList(tv.Data, tv.wideCounts)

	case PropertyTypeMap:
		return decodeMap(tv.Data, tv.wideCounts)

	case PropertyTypeRecord:
		m, err := decodeMap(tv.Data, tv.wideCounts)
		if err != nil {
			return nil, err
		}
		return Record(m), nil

	case PropertyTypePoint:
		if len(tv.Data) < 16 {
			return Point{}, nil
		}
		p := Point{
			Longitude: math.Float64frombits(binary.LittleEndian.Uint64(tv.Data[0:8])),
			Latitude:  math.Float64frombits(binary.LittleEndian.Uint64(tv.Data[8:16])),
		}
		if len(tv.Data) >= 20 {
			p.SRID = int32(binary.LittleEndian.Uint32(tv.Data[16:20]))
		} else {
			p.SRID = DefaultPoint2DSRID
		}
		return p, nil

	case PropertyTypePoint3D:
		if len(tv.Data) < 24 {
			return Point3D{}, nil
		}
		p := Point3D{
			X: math.Float64frombits(binary.LittleEndian.Uint64(tv.Data[0:8])),
			Y: math.Float64frombits(binary.LittleEndian.Uint64(tv.Data[8:16])),
			Z: math.Float64frombits(binary.LittleEndian.Uint64(tv.Data[16:24])),
		}
		if len(tv.Data) >= 28 {
			p.SRID = int32(binary.LittleEndian.Uint32(tv.Data[24:28]))
		} else {
			p.SRID = DefaultPoint3DSRID
		}
		return p, nil

	case PropertyTypeDecimal:
		return Decimal{Value: string(tv.Data)}, nil

	case PropertyTypeSet:
		return decodeSet(tv.Data, tv.wideCounts)

	case PropertyTypeLocalDatetime, PropertyTypeDatetime:
		// LOCAL_DATETIME/DATETIME: 11-byte structured format [year:2][month:1][day:1][hour:1][min:1][sec:1][nanos:4]
		if len(tv.Data) < 7 {
			return LocalDateTime{}, nil
		}
		// year is signed int16 so BCE years (e.g. -44) round-trip.
		year := int(int16(binary.LittleEndian.Uint16(tv.Data[0:2])))
		month := time.Month(tv.Data[2])
		day := int(tv.Data[3])
		hour := int(tv.Data[4])
		min := int(tv.Data[5])
		sec := int(tv.Data[6])
		var nsec int
		if len(tv.Data) >= 11 {
			nsec = int(binary.LittleEndian.Uint32(tv.Data[7:11]))
		}
		return LocalDateTime{Time: time.Date(year, month, day, hour, min, sec, nsec, time.UTC)}, nil

	case PropertyTypeZonedDatetime:
		// ZONED_DATETIME: 13-byte structured format [year:2][month:1][day:1][hour:1][min:1][sec:1][nanos:4][offset_min:2]
		if len(tv.Data) < 7 {
			return ZonedDateTime{}, nil
		}
		// year is signed int16 so BCE years (e.g. -44) round-trip.
		year := int(int16(binary.LittleEndian.Uint16(tv.Data[0:2])))
		month := time.Month(tv.Data[2])
		day := int(tv.Data[3])
		hour := int(tv.Data[4])
		min := int(tv.Data[5])
		sec := int(tv.Data[6])
		var nsec int
		var offset int16
		if len(tv.Data) >= 11 {
			nsec = int(binary.LittleEndian.Uint32(tv.Data[7:11]))
		}
		if len(tv.Data) >= 13 {
			offset = int16(binary.LittleEndian.Uint16(tv.Data[11:13]))
		}
		loc := time.FixedZone("", int(offset)*60)
		return ZonedDateTime{
			Time:          time.Date(year, month, day, hour, min, sec, nsec, loc),
			OffsetMinutes: offset,
		}, nil

	case PropertyTypeLocalTime:
		if len(tv.Data) < 8 {
			return LocalTime{}, nil
		}
		return LocalTime{
			Hour:       tv.Data[0],
			Minute:     tv.Data[1],
			Second:     tv.Data[2],
			Nanosecond: binary.LittleEndian.Uint32(tv.Data[4:8]),
		}, nil

	case PropertyTypeZonedTime:
		if len(tv.Data) < 10 {
			return ZonedTime{}, nil
		}
		return ZonedTime{
			Hour:          tv.Data[0],
			Minute:        tv.Data[1],
			Second:        tv.Data[2],
			Nanosecond:    binary.LittleEndian.Uint32(tv.Data[4:8]),
			OffsetMinutes: int16(binary.LittleEndian.Uint16(tv.Data[8:10])),
		}, nil

	case PropertyTypeYearToMonth:
		if len(tv.Data) < 4 {
			return YearToMonth{}, nil
		}
		return YearToMonth{Months: int32(binary.LittleEndian.Uint32(tv.Data))}, nil

	case PropertyTypeDayToSecond:
		if len(tv.Data) < 12 {
			return DayToSecond{}, nil
		}
		return DayToSecond{
			Seconds:     int64(binary.LittleEndian.Uint64(tv.Data[0:8])),
			Nanoseconds: int32(binary.LittleEndian.Uint32(tv.Data[8:12])),
		}, nil

	case PropertyTypeVector:
		if len(tv.Data) < 4 {
			return Vector{}, nil
		}
		dim := binary.LittleEndian.Uint32(tv.Data[0:4])
		if uint64(4)+uint64(dim)*4 > uint64(len(tv.Data)) {
			return Vector{}, nil
		}
		values := make([]float32, dim)
		for i := uint32(0); i < dim; i++ {
			off := 4 + int(i)*4
			values[i] = math.Float32frombits(binary.LittleEndian.Uint32(tv.Data[off : off+4]))
		}
		return Vector{Values: values}, nil

	case PropertyTypeTable:
		return decodeTable(tv.Data, tv.wideCounts)

	case PropertyTypePath:
		return decodePath(tv.Data, tv.wideCounts)

	case PropertyTypeError:
		return decodeError(tv.Data), nil

	case PropertyTypeNode:
		return decodeNode(tv.Data, tv.wideCounts)

	case PropertyTypeEdge:
		return decodeEdge(tv.Data, tv.wideCounts)

	default:
		// For unsupported types, try to parse as JSON first, then return as string
		if len(tv.Data) > 0 && (tv.Data[0] == '{' || tv.Data[0] == '[') {
			var result interface{}
			if err := json.Unmarshal(tv.Data, &result); err == nil {
				return result, nil
			}
		}
		// Return as string instead of raw bytes to avoid base64 encoding in JSON
		return string(tv.Data), nil
	}
}

// Parameter represents a named query parameter.
type Parameter struct {
	Name  string
	Value *TypedValue
}

// NewParameter creates a new parameter from a name and Go value.
func NewParameter(name string, value interface{}) (*Parameter, error) {
	tv, err := NewTypedValue(value)
	if err != nil {
		return nil, err
	}
	return &Parameter{Name: name, Value: tv}, nil
}

// =============================================================================
// Binary Format Helpers
// =============================================================================

func countHeaderSize(wide bool) int {
	if wide {
		return 4
	}
	return 2
}

// readCount reads a 4-byte uint32 LE count when wide is true, or a 2-byte
// uint16 LE count when wide is false.
func readCount(data []byte, offset int, wide bool, label string) (uint32, int, error) {
	hdr := countHeaderSize(wide)
	if offset+hdr > len(data) {
		if wide {
			return 0, 0, fmt.Errorf("truncated wide %s count at offset %d (remaining %d)", label, offset, len(data)-offset)
		}
		return 0, 0, nil
	}
	if wide {
		return binary.LittleEndian.Uint32(data[offset : offset+4]), 4, nil
	}
	return uint32(binary.LittleEndian.Uint16(data[offset : offset+2])), 2, nil
}

// guardCount validates a decoded count against the remaining payload size and
// returns a safe initial slice/map capacity. When wide is true, an impossible
// count (e.g. 0xFFFFFFFF) fails cleanly with an error instead of OOMing.
func guardCount(count uint32, remaining int, minEntrySize int, wide bool, label string) (int, error) {
	maxPossible := 0
	if remaining > 0 && minEntrySize > 0 {
		maxPossible = remaining / minEntrySize
	}
	if uint64(count) > uint64(maxPossible) {
		if wide {
			return 0, fmt.Errorf("invalid wide %s count %d exceeds remaining %d bytes (min entry %d)", label, count, remaining, minEntrySize)
		}
		return maxPossible, nil
	}
	return int(count), nil
}

// decodeStringWide decodes a length-prefixed string:
//   - wide=false: [len:2 uint16LE][utf8 bytes]
//   - wide=true:  [len:4 uint32LE][utf8 bytes]
// Returns the string, the number of bytes consumed, and any wide-mode error.
func decodeStringWide(data []byte, offset int, wide bool) (string, int, error) {
	hdr := countHeaderSize(wide)
	if offset+hdr > len(data) {
		if wide {
			return "", 0, fmt.Errorf("truncated wide string length at offset %d (remaining %d)", offset, len(data)-offset)
		}
		return "", 0, nil
	}
	var length uint64
	if wide {
		length = uint64(binary.LittleEndian.Uint32(data[offset : offset+4]))
	} else {
		length = uint64(binary.LittleEndian.Uint16(data[offset : offset+2]))
	}
	remaining := uint64(len(data) - (offset + hdr))
	if length > remaining {
		if wide {
			return "", 0, fmt.Errorf("invalid wide string length %d at offset %d (remaining %d)", length, offset, remaining)
		}
		return "", 0, nil
	}
	n := int(length)
	return string(data[offset+hdr : offset+hdr+n]), hdr + n, nil
}

// decodeTypedValueEntryWide decodes a TypedValueEntry:
// [type:1][isNull:1][dataLen:4 uint32LE][data]
// and propagates wide into the nested TypedValue.
func decodeTypedValueEntryWide(data []byte, offset int, wide bool) (*TypedValue, int, error) {
	if offset+6 > len(data) {
		if wide {
			return nil, 0, fmt.Errorf("truncated wide TypedValueEntry header at offset %d (remaining %d)", offset, len(data)-offset)
		}
		return &TypedValue{Type: PropertyTypeNull, IsNull: true}, 0, nil
	}
	tvType := PropertyType(data[offset])
	isNull := data[offset+1] != 0
	dataLen := uint64(binary.LittleEndian.Uint32(data[offset+2 : offset+6]))
	remaining := uint64(len(data) - (offset + 6))
	if dataLen > remaining {
		if wide {
			return nil, 0, fmt.Errorf("invalid wide TypedValueEntry dataLen %d at offset %d (remaining %d)", dataLen, offset, remaining)
		}
		return &TypedValue{Type: PropertyTypeNull, IsNull: true}, 0, nil
	}
	n := int(dataLen)
	tvData := data[offset+6 : offset+6+n]
	return &TypedValue{Type: tvType, Data: tvData, IsNull: isNull, wideCounts: wide}, 6 + n, nil
}

// decodePropertiesBinary decodes binary properties:
//   - wide=false: [count:2][keyLen:2][key][TVE]...
//   - wide=true:  [count:4][keyLen:4][key][TVE]...
// Returns the properties map, the number of bytes consumed, and any wide-mode error.
func decodePropertiesBinary(data []byte, offset int, wide bool) (map[string]interface{}, int, error) {
	hdr := countHeaderSize(wide)
	if offset+hdr > len(data) {
		if wide {
			return nil, 0, fmt.Errorf("truncated wide properties count at offset %d (remaining %d)", offset, len(data)-offset)
		}
		return map[string]interface{}{}, 0, nil
	}
	count, hdrLen, err := readCount(data, offset, wide, "properties")
	if err != nil {
		return nil, 0, err
	}
	pos := offset + hdrLen
	capN, err := guardCount(count, len(data)-pos, hdr+6, wide, "properties")
	if err != nil {
		return nil, 0, err
	}
	result := make(map[string]interface{}, capN)

	for i := uint32(0); i < count; i++ {
		key, keyLen, err := decodeStringWide(data, pos, wide)
		if err != nil {
			return nil, 0, err
		}
		if keyLen == 0 {
			break
		}
		pos += keyLen

		tv, tvLen, err := decodeTypedValueEntryWide(data, pos, wide)
		if err != nil {
			return nil, 0, err
		}
		if tvLen == 0 {
			break
		}
		pos += tvLen

		val, err := tv.ToGo()
		if err != nil && wide {
			return nil, 0, err
		}
		result[key] = val
	}

	return result, pos - offset, nil
}

// decodeNode decodes a node from binary format.
//
// Wire format:
//
//	pre-6.1.147:  [idLen:2][id][labelCount:2][labelLen:2][label]...[properties_binary]
//	6.1.147+:     ...[properties_binary][InternalID:8 LE uint64]
//	wide_counts:  same with 4-byte uint32 LE for idLen/labelCount/labelLen/properties counts.
//
// The 8-byte InternalID trailer is read when present; absent on
// pre-6.1.147 servers, in which case Node.UUID is left empty and
// application code can fall back to Node.ID.
func decodeNode(data []byte, wide bool) (*Node, error) {
	offset := 0
	hdr := countHeaderSize(wide)

	// Decode ID
	id, idLen, err := decodeStringWide(data, offset, wide)
	if err != nil {
		return nil, err
	}
	if idLen == 0 {
		return &Node{ID: "", Labels: []string{}, Properties: map[string]interface{}{}}, nil
	}
	offset += idLen

	// Decode labels
	if offset+hdr > len(data) {
		if wide {
			return nil, fmt.Errorf("truncated wide node label count at offset %d", offset)
		}
		return &Node{ID: id, Labels: []string{}, Properties: map[string]interface{}{}}, nil
	}
	labelCount, hdrLen, err := readCount(data, offset, wide, "node labels")
	if err != nil {
		return nil, err
	}
	offset += hdrLen

	capLabels, err := guardCount(labelCount, len(data)-offset, hdr, wide, "node labels")
	if err != nil {
		return nil, err
	}
	labels := make([]string, 0, capLabels)
	for i := uint32(0); i < labelCount; i++ {
		label, labelLen, err := decodeStringWide(data, offset, wide)
		if err != nil {
			return nil, err
		}
		if labelLen == 0 {
			break
		}
		labels = append(labels, label)
		offset += labelLen
	}

	// Decode properties
	properties, propsLen, err := decodePropertiesBinary(data, offset, wide)
	if err != nil {
		return nil, err
	}
	offset += propsLen

	// Decode optional InternalID trailer (6.1.147+ wire format).
	uuid := decodeInternalIDTrailer(data, offset)

	return &Node{ID: id, UUID: uuid, Labels: labels, Properties: properties}, nil
}

// decodeEdge decodes an edge from binary format. See decodeNode for
// the InternalID trailer semantics.
func decodeEdge(data []byte, wide bool) (*Edge, error) {
	offset := 0

	id, idLen, err := decodeStringWide(data, offset, wide)
	if err != nil {
		return nil, err
	}
	if idLen == 0 {
		return &Edge{ID: "", Label: "", FromNodeID: "", ToNodeID: "", Properties: map[string]interface{}{}}, nil
	}
	offset += idLen

	label, labelLen, err := decodeStringWide(data, offset, wide)
	if err != nil {
		return nil, err
	}
	if labelLen == 0 {
		return &Edge{ID: id, Label: "", FromNodeID: "", ToNodeID: "", Properties: map[string]interface{}{}}, nil
	}
	offset += labelLen

	fromNodeID, fromLen, err := decodeStringWide(data, offset, wide)
	if err != nil {
		return nil, err
	}
	if fromLen == 0 {
		return &Edge{ID: id, Label: label, FromNodeID: "", ToNodeID: "", Properties: map[string]interface{}{}}, nil
	}
	offset += fromLen

	toNodeID, toLen, err := decodeStringWide(data, offset, wide)
	if err != nil {
		return nil, err
	}
	if toLen == 0 {
		return &Edge{ID: id, Label: label, FromNodeID: fromNodeID, ToNodeID: "", Properties: map[string]interface{}{}}, nil
	}
	offset += toLen

	properties, propsLen, err := decodePropertiesBinary(data, offset, wide)
	if err != nil {
		return nil, err
	}
	offset += propsLen

	uuid := decodeInternalIDTrailer(data, offset)

	return &Edge{ID: id, UUID: uuid, Label: label, FromNodeID: fromNodeID, ToNodeID: toNodeID, Properties: properties}, nil
}

// decodeInternalIDTrailer reads the 8-byte little-endian uint64
// InternalID emitted by gqldb 6.1.147+ servers at the tail of every
// encoded node/edge payload. Returns the value formatted as a decimal
// string. Returns "" when the trailer is missing (pre-6.1.147 wire
// format) so application code can fall back to `_id`.
func decodeInternalIDTrailer(data []byte, offset int) string {
	if offset+8 > len(data) {
		return ""
	}
	id := binary.LittleEndian.Uint64(data[offset : offset+8])
	return strconv.FormatUint(id, 10)
}

// decodePath decodes a path from binary format.
// Format:
//   - wide=false: [nodeCount:2][nodeLen:4][nodeData]...[edgeCount:2][edgeLen:4][edgeData]...
//   - wide=true:  [nodeCount:4][nodeLen:4][nodeData(wide)]...[edgeCount:4][edgeLen:4][edgeData(wide)]...
func decodePath(data []byte, wide bool) (Path, error) {
	offset := 0
	hdr := countHeaderSize(wide)

	// Decode nodes
	if offset+hdr > len(data) {
		if wide {
			return Path{}, fmt.Errorf("truncated wide path node count at offset %d", offset)
		}
		return Path{Nodes: []*Node{}, Edges: []*Edge{}}, nil
	}
	nodeCount, hdrLen, err := readCount(data, offset, wide, "path nodes")
	if err != nil {
		return Path{}, err
	}
	offset += hdrLen

	capNodes, err := guardCount(nodeCount, len(data)-offset, 4, wide, "path nodes")
	if err != nil {
		return Path{}, err
	}
	nodes := make([]*Node, 0, capNodes)
	for i := uint32(0); i < nodeCount; i++ {
		if offset+4 > len(data) {
			if wide {
				return Path{}, fmt.Errorf("truncated wide path node length at index %d", i)
			}
			break
		}
		nodeLen := uint64(binary.LittleEndian.Uint32(data[offset : offset+4]))
		offset += 4

		if nodeLen > uint64(len(data)-offset) {
			if wide {
				return Path{}, fmt.Errorf("invalid wide path node length %d at index %d (remaining %d)", nodeLen, i, len(data)-offset)
			}
			break
		}
		nodeData := data[offset : offset+int(nodeLen)]
		node, err := decodeNode(nodeData, wide)
		if err != nil {
			return Path{}, err
		}
		nodes = append(nodes, node)
		offset += int(nodeLen)
	}

	// Decode edges
	if offset+hdr > len(data) {
		if wide {
			return Path{}, fmt.Errorf("truncated wide path edge count at offset %d", offset)
		}
		return Path{Nodes: nodes, Edges: []*Edge{}}, nil
	}
	edgeCount, hdrLen, err := readCount(data, offset, wide, "path edges")
	if err != nil {
		return Path{}, err
	}
	offset += hdrLen

	capEdges, err := guardCount(edgeCount, len(data)-offset, 4, wide, "path edges")
	if err != nil {
		return Path{}, err
	}
	edges := make([]*Edge, 0, capEdges)
	for i := uint32(0); i < edgeCount; i++ {
		if offset+4 > len(data) {
			if wide {
				return Path{}, fmt.Errorf("truncated wide path edge length at index %d", i)
			}
			break
		}
		edgeLen := uint64(binary.LittleEndian.Uint32(data[offset : offset+4]))
		offset += 4

		if edgeLen > uint64(len(data)-offset) {
			if wide {
				return Path{}, fmt.Errorf("invalid wide path edge length %d at index %d (remaining %d)", edgeLen, i, len(data)-offset)
			}
			break
		}
		edgeData := data[offset : offset+int(edgeLen)]
		edge, err := decodeEdge(edgeData, wide)
		if err != nil {
			return Path{}, err
		}
		edges = append(edges, edge)
		offset += int(edgeLen)
	}

	return Path{Nodes: nodes, Edges: edges}, nil
}

// decodeTable decodes a table from binary format.
// Format:
//   - wide=false: [colCount:2][colLen:2][col]...[rowCount:2][cellCount:2][TVE]...
//   - wide=true:  [colCount:4][colLen:4][col]...[rowCount:4][cellCount:4][TVE]...
func decodeTable(data []byte, wide bool) (GqldbTable, error) {
	offset := 0
	hdr := countHeaderSize(wide)

	// Decode columns
	if offset+hdr > len(data) {
		if wide {
			return GqldbTable{}, fmt.Errorf("truncated wide table column count at offset %d", offset)
		}
		return GqldbTable{Columns: []string{}, Rows: [][]interface{}{}}, nil
	}
	colCount, hdrLen, err := readCount(data, offset, wide, "table columns")
	if err != nil {
		return GqldbTable{}, err
	}
	offset += hdrLen

	capCols, err := guardCount(colCount, len(data)-offset, hdr, wide, "table columns")
	if err != nil {
		return GqldbTable{}, err
	}
	columns := make([]string, 0, capCols)
	for i := uint32(0); i < colCount; i++ {
		col, colLen, err := decodeStringWide(data, offset, wide)
		if err != nil {
			return GqldbTable{}, err
		}
		if colLen == 0 {
			break
		}
		columns = append(columns, col)
		offset += colLen
	}

	// Decode rows
	if offset+hdr > len(data) {
		if wide {
			return GqldbTable{}, fmt.Errorf("truncated wide table row count at offset %d", offset)
		}
		return GqldbTable{Columns: columns, Rows: [][]interface{}{}}, nil
	}
	rowCount, hdrLen, err := readCount(data, offset, wide, "table rows")
	if err != nil {
		return GqldbTable{}, err
	}
	offset += hdrLen

	capRows, err := guardCount(rowCount, len(data)-offset, hdr, wide, "table rows")
	if err != nil {
		return GqldbTable{}, err
	}
	rows := make([][]interface{}, 0, capRows)
	for i := uint32(0); i < rowCount; i++ {
		if offset+hdr > len(data) {
			if wide {
				return GqldbTable{}, fmt.Errorf("truncated wide table cell count at row %d", i)
			}
			break
		}
		cellCount, cHdrLen, err := readCount(data, offset, wide, "table cells")
		if err != nil {
			return GqldbTable{}, err
		}
		offset += cHdrLen

		capCells, err := guardCount(cellCount, len(data)-offset, 6, wide, "table cells")
		if err != nil {
			return GqldbTable{}, err
		}
		row := make([]interface{}, 0, capCells)
		for j := uint32(0); j < cellCount; j++ {
			tv, tvLen, err := decodeTypedValueEntryWide(data, offset, wide)
			if err != nil {
				return GqldbTable{}, err
			}
			if tvLen == 0 {
				break
			}
			val, err := tv.ToGo()
			if err != nil && wide {
				return GqldbTable{}, err
			}
			row = append(row, val)
			offset += tvLen
		}
		rows = append(rows, row)
	}

	return GqldbTable{Columns: columns, Rows: rows}, nil
}

// decodeError decodes an error from binary/JSON format.
func decodeError(data []byte) *GqldbError {
	var errVal GqldbError
	if err := json.Unmarshal(data, &errVal); err != nil {
		// If not valid JSON, treat data as plain error message
		return &GqldbError{Message: string(data)}
	}
	return &errVal
}
