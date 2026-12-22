package types

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestListAndSetRoundTripLengths(t *testing.T) {
	lengths := []int{0, 1, 90, 91, 92, 347}

	for _, n := range lengths {
		t.Run(fmt.Sprintf("list_len_%d", n), func(t *testing.T) {
			input := make([]interface{}, n)
			for i := 0; i < n; i++ {
				input[i] = int64(i)
			}

			tv, err := NewTypedValue(input)
			if err != nil {
				t.Fatalf("NewTypedValue(list len %d) failed: %v", n, err)
			}
			if tv.Type != PropertyTypeList {
				t.Fatalf("expected PropertyTypeList, got %v", tv.Type)
			}
			if n%256 == 91 && (len(tv.Data) == 0 || tv.Data[0] != '[') {
				t.Fatalf("expected binary header byte 0 to be '[' (0x5B) for len %d", n)
			}

			got, err := tv.ToGo()
			if err != nil {
				t.Fatalf("ToGo(list len %d) failed: %v", n, err)
			}
			gotList, ok := got.([]interface{})
			if !ok {
				t.Fatalf("expected []interface{}, got %T", got)
			}
			if !reflect.DeepEqual(gotList, input) {
				t.Fatalf("list round-trip mismatch at len %d: got len %d", n, len(gotList))
			}
		})

		t.Run(fmt.Sprintf("set_len_%d", n), func(t *testing.T) {
			input := make(Set, n)
			for i := 0; i < n; i++ {
				input[i] = fmt.Sprintf("item-%d", i)
			}

			tv, err := NewTypedValue(input)
			if err != nil {
				t.Fatalf("NewTypedValue(set len %d) failed: %v", n, err)
			}
			if tv.Type != PropertyTypeSet {
				t.Fatalf("expected PropertyTypeSet, got %v", tv.Type)
			}
			if n%256 == 91 && (len(tv.Data) == 0 || tv.Data[0] != '[') {
				t.Fatalf("expected binary header byte 0 to be '[' (0x5B) for len %d", n)
			}

			got, err := tv.ToGo()
			if err != nil {
				t.Fatalf("ToGo(set len %d) failed: %v", n, err)
			}
			gotSet, ok := got.(Set)
			if !ok {
				t.Fatalf("expected Set, got %T", got)
			}
			if !reflect.DeepEqual(gotSet, input) {
				t.Fatalf("set round-trip mismatch at len %d: got len %d", n, len(gotSet))
			}
		})
	}
}

func TestListAndSetLen91EndingWithClosingBracket(t *testing.T) {
	const n = 91

	listInput := make([]interface{}, n)
	setInput := make(Set, n)
	for i := 0; i < n; i++ {
		s := fmt.Sprintf("elem-%d]", i)
		listInput[i] = s
		setInput[i] = s
	}

	tvList, err := NewTypedValue(listInput)
	if err != nil {
		t.Fatalf("NewTypedValue(list) failed: %v", err)
	}
	if tvList.Data[0] != '[' || tvList.Data[len(tvList.Data)-1] != ']' {
		t.Fatalf("expected binary payload to start with '[' and end with ']', got first=0x%02x last=0x%02x",
			tvList.Data[0], tvList.Data[len(tvList.Data)-1])
	}

	gotListVal, err := tvList.ToGo()
	if err != nil {
		t.Fatalf("ToGo(list) failed: %v", err)
	}
	if !reflect.DeepEqual(gotListVal, listInput) {
		t.Fatalf("91-element list ending with ']' failed round-trip")
	}

	tvSet, err := NewTypedValue(setInput)
	if err != nil {
		t.Fatalf("NewTypedValue(set) failed: %v", err)
	}
	if tvSet.Data[0] != '[' || tvSet.Data[len(tvSet.Data)-1] != ']' {
		t.Fatalf("expected binary payload to start with '[' and end with ']', got first=0x%02x last=0x%02x",
			tvSet.Data[0], tvSet.Data[len(tvSet.Data)-1])
	}

	gotSetVal, err := tvSet.ToGo()
	if err != nil {
		t.Fatalf("ToGo(set) failed: %v", err)
	}
	if !reflect.DeepEqual(gotSetVal, setInput) {
		t.Fatalf("91-element set ending with ']' failed round-trip")
	}
}

func TestLegacyJSONListAndSetDecode(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want []interface{}
	}{
		{"empty", `[]`, []interface{}{}},
		{"numbers", `[1, 2, 3]`, []interface{}{float64(1), float64(2), float64(3)}},
		{"mixed", `["a", true, null]`, []interface{}{"a", true, nil}},
	}

	for _, tt := range tests {
		t.Run("list_"+tt.name, func(t *testing.T) {
			tv := &TypedValue{Type: PropertyTypeList, Data: []byte(tt.raw)}
			got, err := tv.ToGo()
			if err != nil {
				t.Fatalf("ToGo(%s) failed: %v", tt.raw, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ToGo(%s) = %#v, want %#v", tt.raw, got, tt.want)
			}
		})

		t.Run("set_"+tt.name, func(t *testing.T) {
			tv := &TypedValue{Type: PropertyTypeSet, Data: []byte(tt.raw)}
			got, err := tv.ToGo()
			if err != nil {
				t.Fatalf("ToGo(%s) failed: %v", tt.raw, err)
			}
			if !reflect.DeepEqual(got, Set(tt.want)) {
				t.Fatalf("ToGo(%s) = %#v, want %#v", tt.raw, got, Set(tt.want))
			}
		})
	}

	t.Run("invalid_json_returns_error", func(t *testing.T) {
		tv := &TypedValue{Type: PropertyTypeList, Data: []byte("[invalid")}
		if _, err := tv.ToGo(); err == nil {
			t.Fatalf("expected error for malformed JSON list, got nil")
		}
	})
}

func TestEncodeUint16OverflowReturnsError(t *testing.T) {
	const overMax = math.MaxUint16 + 1

	t.Run("encodeList_overflow", func(t *testing.T) {
		vals := make([]interface{}, overMax)
		if _, err := encodeList(vals); err == nil {
			t.Fatalf("expected error for list with %d elements, got nil", overMax)
		}
	})

	t.Run("encodeSet_overflow", func(t *testing.T) {
		vals := make(Set, overMax)
		if _, err := encodeSet(vals); err == nil {
			t.Fatalf("expected error for set with %d elements, got nil", overMax)
		}
	})

	t.Run("encodeMap_entry_count_overflow", func(t *testing.T) {
		m := make(map[string]interface{}, overMax)
		for i := 0; i < overMax; i++ {
			m[strconv.Itoa(i)] = nil
		}
		if _, err := encodeMap(m); err == nil {
			t.Fatalf("expected error for map with %d entries, got nil", overMax)
		}
	})

	t.Run("encodeMap_key_length_overflow", func(t *testing.T) {
		longKey := strings.Repeat("k", overMax)
		m := map[string]interface{}{longKey: int64(1)}
		if _, err := encodeMap(m); err == nil {
			t.Fatalf("expected error for map key of %d bytes, got nil", overMax)
		}
		if _, err := NewTypedValue(Record(m)); err == nil {
			t.Fatalf("expected error for Record key of %d bytes, got nil", overMax)
		}
	})

	t.Run("encodeMap_key_length_exact_max_succeeds", func(t *testing.T) {
		maxKey := strings.Repeat("k", math.MaxUint16)
		m := map[string]interface{}{maxKey: int64(42)}
		tv, err := encodeMap(m)
		if err != nil {
			t.Fatalf("expected map key of %d bytes to succeed, got: %v", math.MaxUint16, err)
		}
		got, err := tv.ToGo()
		if err != nil {
			t.Fatalf("ToGo failed for max-length map key: %v", err)
		}
		gotMap, ok := got.(map[string]interface{})
		if !ok || gotMap[maxKey] != int64(42) {
			t.Fatalf("max-length map key did not round-trip")
		}
	})
}
