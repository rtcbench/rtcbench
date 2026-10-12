package vp9

import (
	"errors"
	"testing"
)

func TestFlexibleReferenceValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		refs []byte
		want [3]uint8
		err  bool
	}{
		{"one", []byte{254}, [3]uint8{127}, false},
		{"three", []byte{3, 5, 6}, [3]uint8{1, 2, 3}, false},
		{"duplicate retained", []byte{3, 2}, [3]uint8{1, 1}, false},
		{"zero", []byte{0}, [3]uint8{}, true},
		{"excess", []byte{3, 5, 7}, [3]uint8{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := append([]byte{0xd0, 0x80, 5}, tc.refs...)
			var desc PayloadDescriptor
			err := ParseVP9PayloadDescriptor(payload, &desc)
			if tc.err {
				if !errors.Is(err, ErrInvalidReference) {
					t.Fatalf("error=%v", err)
				}
				return
			}
			if err != nil || desc.NumRefs != uint8(len(tc.refs)) || desc.PDiff != tc.want {
				t.Fatalf("refs=%v count=%d error=%v", desc.PDiff, desc.NumRefs, err)
			}
			if err = ParseVP9PayloadDescriptor([]byte{0x0c}, &desc); err != nil || desc.NumRefs != 0 || desc.PDiff != [3]uint8{} {
				t.Fatalf("descriptor references leaked on reuse: %+v error=%v", desc, err)
			}
		})
	}
}
