package types

import (
	"encoding/binary"
	"math/big"
	"testing"
)

// G-B3: typed-nil *TypedValue and *big.Float must yield null TypedValue
// instead of propagating a nil pointer or panicking inside (*big.Float).Text.
func TestNewTypedValue_TypedNilPointers(t *testing.T) {
	t.Run("nil *TypedValue", func(t *testing.T) {
		var nilTV *TypedValue
		tv, err := NewTypedValue(nilTV)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if tv == nil || tv.Type != PropertyTypeNull || !tv.IsNull {
			t.Fatalf("got %+v, want null TypedValue", tv)
		}
	})

	t.Run("nil *big.Float", func(t *testing.T) {
		var nilBF *big.Float
		tv, err := NewTypedValue(nilBF)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if tv == nil || tv.Type != PropertyTypeNull || !tv.IsNull {
			t.Fatalf("got %+v, want null TypedValue", tv)
		}
	})
}

// G-B3: PropertyTypeVector decoder must not overflow uint32 on dim*4 when
// decoding adversarial/corrupt payloads (e.g. dim = 0x40000000 wraps to 0).
func TestToGo_VectorDimOverflowDoesNotPanicOrOOM(t *testing.T) {
	for _, dim := range []uint32{0x40000000, 0x40000001, 0x80000000, 0xFFFFFFFF} {
		data := make([]byte, 4)
		binary.LittleEndian.PutUint32(data[0:4], dim)
		tv := &TypedValue{
			Type: PropertyTypeVector,
			Data: data,
		}
		got, err := tv.ToGo()
		if err != nil {
			t.Fatalf("dim=0x%x: unexpected error: %v", dim, err)
		}
		vec, ok := got.(Vector)
		if !ok {
			t.Fatalf("dim=0x%x: got %T, want Vector", dim, got)
		}
		if len(vec.Values) != 0 {
			t.Fatalf("dim=0x%x: got %d values, want 0", dim, len(vec.Values))
		}
	}

	// Control: a valid 2-element vector still decodes properly.
	encoded, err := NewTypedValue(Vector{Values: []float32{1.5, -2.25}})
	if err != nil {
		t.Fatalf("encode valid vector: %v", err)
	}
	decoded, err := encoded.ToGo()
	if err != nil {
		t.Fatalf("decode valid vector: %v", err)
	}
	vec := decoded.(Vector)
	if len(vec.Values) != 2 || vec.Values[0] != 1.5 || vec.Values[1] != -2.25 {
		t.Fatalf("decoded valid vector = %+v, want [1.5 -2.25]", vec.Values)
	}
}
