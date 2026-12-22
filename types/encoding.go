package types

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
)

// encodeList encodes a list of values into bytes.
// Binary format: [count:2 uint16LE][TypedValueEntry]...
// TypedValueEntry: [type:1][isNull:1][dataLen:4 uint32LE][data]
func encodeList(values []interface{}) (*TypedValue, error) {
	if len(values) > math.MaxUint16 {
		return nil, fmt.Errorf("list length %d exceeds maximum uint16 count %d", len(values), math.MaxUint16)
	}

	var data []byte

	// Write count (2 bytes)
	countBytes := make([]byte, 2)
	binary.LittleEndian.PutUint16(countBytes, uint16(len(values)))
	data = append(data, countBytes...)

	for _, v := range values {
		tv, err := NewTypedValue(v)
		if err != nil {
			return nil, err
		}
		data = append(data, encodeTypedValueEntry(tv)...)
	}

	return &TypedValue{Type: PropertyTypeList, Data: data}, nil
}

// encodeTypedValueEntry encodes a TypedValue to binary format.
// Format: [type:1][isNull:1][dataLen:4 uint32LE][data]
func encodeTypedValueEntry(tv *TypedValue) []byte {
	result := make([]byte, 6+len(tv.Data))
	result[0] = byte(tv.Type)
	if tv.IsNull {
		result[1] = 1
	} else {
		result[1] = 0
	}
	binary.LittleEndian.PutUint32(result[2:6], uint32(len(tv.Data)))
	if len(tv.Data) > 0 {
		copy(result[6:], tv.Data)
	}
	return result
}

// isValidBinaryList reports whether data matches the exact binary list wire layout:
// [count:2 uint16LE][TypedValueEntry]... where every entry's header and payload
// fit within data and the entries consume data completely.
func isValidBinaryList(data []byte) bool {
	if len(data) < 2 {
		return false
	}
	count := int(binary.LittleEndian.Uint16(data[0:2]))
	offset := 2
	for i := 0; i < count; i++ {
		if offset+6 > len(data) {
			return false
		}
		if data[offset+1] > 1 {
			return false
		}
		dataLen := uint64(binary.LittleEndian.Uint32(data[offset+2 : offset+6]))
		if dataLen > uint64(len(data)-(offset+6)) {
			return false
		}
		offset += 6 + int(dataLen)
	}
	return offset == len(data)
}

// decodeList decodes a list from bytes.
// Supports binary format (2-byte narrow or 4-byte wide) and, in narrow mode
// only, legacy JSON format (e.g., "[1,2,3]").
// Binary format: [count:2|4 LE][TypedValueEntry]...
func decodeList(data []byte, wide bool) ([]interface{}, error) {
	if len(data) == 0 {
		return nil, nil
	}

	// Skip legacy JSON 0x5B ('[') fallback whenever wide is true so a 4-byte
	// binary list of length 91 (0x5B 0x00 0x00 0x00) is never misparsed as JSON.
	// In narrow mode, binary lists whose length satisfies count%256 == 91 begin
	// with '[' too; prefer exact binary framing over JSON.
	if !wide && data[0] == '[' && !isValidBinaryList(data) {
		var result []interface{}
		if err := json.Unmarshal(data, &result); err != nil {
			return nil, err
		}
		return result, nil
	}

	hdr := countHeaderSize(wide)
	if len(data) < hdr {
		if wide {
			return nil, fmt.Errorf("truncated wide list count (len %d)", len(data))
		}
		return nil, nil
	}

	count, offset, err := readCount(data, 0, wide, "list")
	if err != nil {
		return nil, err
	}

	capN, err := guardCount(count, len(data)-offset, 6, wide, "list")
	if err != nil {
		return nil, err
	}
	result := make([]interface{}, 0, capN)

	for i := uint32(0); i < count; i++ {
		if !wide && offset >= len(data) {
			break
		}
		tv, tvLen, err := decodeTypedValueEntryWide(data, offset, wide)
		if err != nil {
			return nil, err
		}
		if tvLen == 0 {
			break
		}
		offset += tvLen

		val, err := tv.ToGo()
		if err != nil {
			return nil, err
		}
		result = append(result, val)
	}

	return result, nil
}

// encodeMap encodes a map into bytes.
// Binary format: [count:2][keyLen:2][key][TVE]...
func encodeMap(m map[string]interface{}) (*TypedValue, error) {
	if len(m) > math.MaxUint16 {
		return nil, fmt.Errorf("map length %d exceeds maximum uint16 count %d", len(m), math.MaxUint16)
	}

	var data []byte

	// Write count (2 bytes)
	countBytes := make([]byte, 2)
	binary.LittleEndian.PutUint16(countBytes, uint16(len(m)))
	data = append(data, countBytes...)

	for k, v := range m {
		// Write key (length-prefixed with 2 bytes)
		keyBytes := []byte(k)
		if len(keyBytes) > math.MaxUint16 {
			return nil, fmt.Errorf("map key length %d exceeds maximum uint16 length %d", len(keyBytes), math.MaxUint16)
		}
		keyLenBytes := make([]byte, 2)
		binary.LittleEndian.PutUint16(keyLenBytes, uint16(len(keyBytes)))
		data = append(data, keyLenBytes...)
		data = append(data, keyBytes...)

		// Write value as TypedValueEntry
		tv, err := NewTypedValue(v)
		if err != nil {
			return nil, err
		}
		data = append(data, encodeTypedValueEntry(tv)...)
	}

	return &TypedValue{Type: PropertyTypeMap, Data: data}, nil
}

// decodeMap decodes a map from bytes.
// Binary format:
//   - wide=false: [count:2][keyLen:2][key][TVE]...
//   - wide=true:  [count:4][keyLen:4][key][TVE]...
func decodeMap(data []byte, wide bool) (map[string]interface{}, error) {
	if len(data) == 0 {
		return nil, nil
	}
	hdr := countHeaderSize(wide)
	if len(data) < hdr {
		if wide {
			return nil, fmt.Errorf("truncated wide map count (len %d)", len(data))
		}
		return nil, nil
	}

	count, offset, err := readCount(data, 0, wide, "map")
	if err != nil {
		return nil, err
	}

	capN, err := guardCount(count, len(data)-offset, hdr+6, wide, "map")
	if err != nil {
		return nil, err
	}
	result := make(map[string]interface{}, capN)

	for i := uint32(0); i < count; i++ {
		if !wide && offset >= len(data) {
			break
		}
		// Read key
		key, keyLen, err := decodeStringWide(data, offset, wide)
		if err != nil {
			return nil, err
		}
		if keyLen == 0 {
			break
		}
		offset += keyLen

		// Read value as TypedValueEntry
		tv, tvLen, err := decodeTypedValueEntryWide(data, offset, wide)
		if err != nil {
			return nil, err
		}
		if tvLen == 0 {
			break
		}
		offset += tvLen

		val, err := tv.ToGo()
		if err != nil {
			return nil, err
		}
		result[key] = val
	}

	return result, nil
}

// encodeSet encodes a set of values into bytes (same format as list).
func encodeSet(values Set) (*TypedValue, error) {
	if len(values) > math.MaxUint16 {
		return nil, fmt.Errorf("set length %d exceeds maximum uint16 count %d", len(values), math.MaxUint16)
	}

	var data []byte

	// Write count (2 bytes)
	countBytes := make([]byte, 2)
	binary.LittleEndian.PutUint16(countBytes, uint16(len(values)))
	data = append(data, countBytes...)

	for _, v := range values {
		tv, err := NewTypedValue(v)
		if err != nil {
			return nil, err
		}
		data = append(data, encodeTypedValueEntry(tv)...)
	}

	return &TypedValue{Type: PropertyTypeSet, Data: data}, nil
}

// decodeSet decodes a set from bytes (same format as list).
func decodeSet(data []byte, wide bool) (Set, error) {
	list, err := decodeList(data, wide)
	if err != nil {
		return nil, err
	}
	return Set(list), nil
}
