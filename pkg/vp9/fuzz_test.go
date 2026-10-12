package vp9

import "testing"

func FuzzPayloadDescriptor(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0x0c})
	f.Add([]byte{0xbc, 0x80, 0x01, 0x20, 0x02})
	f.Fuzz(func(t *testing.T, data []byte) {
		var descriptor PayloadDescriptor
		_ = ParseVP9PayloadDescriptor(data, &descriptor)
	})
}

func FuzzFrameHeader(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0x82, 0x49, 0x83, 0x42, 0, 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		ParseFrameHeader(data)
	})
}
