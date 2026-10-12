package vp9

import (
	"errors"
)

var ErrEmptyPayload = errors.New("empty payload")
var ErrTruncatedDescriptor = errors.New("truncated descriptor")
var ErrInvalidReference = errors.New("invalid VP9 reference")

type PayloadDescriptor struct {
	I         uint8
	P         uint8
	L         uint8
	F         uint8
	B         uint8
	E         uint8
	V         uint8
	Z         uint8
	M         uint8
	NumRefs   uint8
	PDiff     [3]uint8
	PictureID uint16
	TID       uint8
	UBit      uint8
	SID       uint8
	DBit      uint8
	TL0PicIdx uint8
	SSPresent uint8

	SSNumLayers         uint8
	SSResolutionPresent uint8
	SSWidths            [MaxSSLayers]uint16
	SSHeights           [MaxSSLayers]uint16

	// ByteLength total VP9 payload descriptor size in bytes
	ByteLength int
}

const MaxSSLayers = 8

// ParseVP9PayloadDescriptor parses the VP9 payload descriptor from RTP payload
func ParseVP9PayloadDescriptor(payload []byte, desc *PayloadDescriptor) error {
	if len(payload) == 0 {
		return ErrEmptyPayload
	}

	*desc = PayloadDescriptor{} // zero out caller's memory

	firstByte := payload[0]
	desc.I = (firstByte >> 7) & 1
	desc.P = (firstByte >> 6) & 1
	desc.L = (firstByte >> 5) & 1
	desc.F = (firstByte >> 4) & 1
	desc.B = (firstByte >> 3) & 1
	desc.E = (firstByte >> 2) & 1
	desc.V = (firstByte >> 1) & 1
	desc.Z = firstByte & 1

	ptr := 1

	// Parse optional Picture ID
	if desc.I != 0 {
		if ptr >= len(payload) {
			desc.ByteLength = ptr
			return ErrTruncatedDescriptor
		}
		pictureIDByte := payload[ptr]
		ptr++

		desc.PictureID = uint16(pictureIDByte & 0x7F) // Lower 7 bits
		if pictureIDByte&0x80 != 0 {                  // Extended Picture ID
			if ptr >= len(payload) {
				desc.ByteLength = ptr
				return ErrTruncatedDescriptor
			}
			desc.PictureID = (desc.PictureID << 8) | uint16(payload[ptr])
			ptr++
			desc.M = 1
		} else {
			desc.M = 0
		}
	}

	// Parse Layer indices if L is set
	if desc.L != 0 {
		if ptr >= len(payload) {
			desc.ByteLength = ptr
			return ErrTruncatedDescriptor
		}

		layerByte := payload[ptr]
		ptr++

		desc.TID = (layerByte >> 5) & 0x07  // Temporal ID (TID)
		desc.UBit = (layerByte >> 4) & 0x01 // U bit
		desc.SID = (layerByte >> 1) & 0x07  // Spatial ID (SID)
		desc.DBit = layerByte & 0x01        // D bit

		if desc.F == 0 {
			if ptr >= len(payload) {
				desc.ByteLength = ptr
				return ErrTruncatedDescriptor
			}
			desc.TL0PicIdx = payload[ptr] // Temporal Layer 0 Picture Index
			ptr++
		}
	}

	if desc.P != 0 && desc.F != 0 {
		for i := 0; i < 3; i++ {
			if ptr >= len(payload) {
				desc.ByteLength = ptr
				return ErrTruncatedDescriptor
			}
			pdiff := payload[ptr]
			ptr++
			if pdiff>>1 == 0 || (i == 2 && pdiff&1 != 0) {
				desc.ByteLength = ptr
				return ErrInvalidReference
			}
			desc.PDiff[i] = pdiff >> 1
			desc.NumRefs++
			if (pdiff & 0x01) == 0 {
				break
			}
		}
	}

	// Parse Scalability Structure (SS) if V is set
	if desc.V != 0 {
		desc.SSPresent = 1

		if ptr >= len(payload) {
			desc.ByteLength = ptr
			return ErrTruncatedDescriptor
		}

		ss := payload[ptr]
		ptr++

		nS := (ss >> 5) & 0x07
		y := (ss >> 4) & 0x01
		g := (ss >> 3) & 0x01

		desc.SSNumLayers = nS + 1

		if y != 0 {
			need := int(nS+1) * 4
			if ptr+need > len(payload) {
				desc.ByteLength = ptr
				return ErrTruncatedDescriptor
			}
			for i := 0; i <= int(nS); i++ {
				off := ptr + i*4
				desc.SSWidths[i] = uint16(payload[off])<<8 | uint16(payload[off+1])
				desc.SSHeights[i] = uint16(payload[off+2])<<8 | uint16(payload[off+3])
			}
			desc.SSResolutionPresent = 1
			ptr += need
		}

		if g != 0 {
			if ptr >= len(payload) {
				desc.ByteLength = ptr
				return ErrTruncatedDescriptor
			}

			nG := payload[ptr]
			ptr++

			for i := 0; i < int(nG); i++ {
				if ptr >= len(payload) {
					desc.ByteLength = ptr
					return ErrTruncatedDescriptor
				}

				pgByte := payload[ptr]
				ptr++

				r := (pgByte >> 2) & 0x03
				if ptr+int(r) > len(payload) {
					desc.ByteLength = ptr
					return ErrTruncatedDescriptor
				}
				ptr += int(r)
			}
		}
	} else {
		desc.SSPresent = 0
	}

	desc.ByteLength = ptr
	return nil
}

func (desc *PayloadDescriptor) IsKeyframe() bool {
	// P bit set => inter-picture predicted => not a keyframe
	if desc.P != 0 {
		return false
	}

	// No layer indices => P=0 implies keyframe
	if desc.L == 0 {
		return true
	}

	// Layered VP9:
	// Keyframe if base spatial layer, or no interlayer dependency
	return desc.SID == 0 || desc.DBit == 0
}
