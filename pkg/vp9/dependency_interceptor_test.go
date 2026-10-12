package vp9

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

func ddStream(t *testing.T, exts ...interceptor.RTPHeaderExtension) (interceptor.RTPWriter, *[]rtp.Packet) {
	t.Helper()
	i, err := DependencyDescriptorFactory{Widths: []uint16{480, 960, 1920}, Heights: []uint16{270, 540, 1080}}.NewInterceptor("")
	if err != nil {
		t.Fatal(err)
	}
	var wire []rtp.Packet
	info := &interceptor.StreamInfo{SSRC: 1, SSRCRetransmission: 2, MimeType: "video/VP9", RTPHeaderExtensions: exts}
	w := i.BindLocalStream(info, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
		wire = append(wire, rtp.Packet{Header: h.Clone(), Payload: append([]byte(nil), p...)})
		return len(p), nil
	}))
	return w, &wire
}

func sendPictures(t *testing.T, w interceptor.RTPWriter) {
	t.Helper()
	p := &SVCPayloader{Config: SVCLayerConfig{NumSpatialLayers: 3, NumTemporalLayers: 3, Widths: []uint16{480, 960, 1920}, Heights: []uint16{270, 540, 1080}}}
	seq := uint16(100)
	for picture, tid := range []uint8{0, 2, 1, 2} {
		for sid := range uint8(3) {
			payloads := p.PayloadSVC(1200, bytes.Repeat([]byte{0x87}, 2000), SVCFrameInfo{SID: sid, TID: tid, IsKeyframe: picture == 0})
			for k, payload := range payloads {
				h := &rtp.Header{Version: 2, SSRC: 1, SequenceNumber: seq, Marker: sid == 2 && k == len(payloads)-1}
				if _, err := w.Write(h, payload, nil); err != nil {
					t.Fatal(err)
				}
				seq++
			}
		}
		p.AdvancePicture(tid)
	}
}

func TestDependencyDescriptorOnVP9Packets(t *testing.T) {
	w, wire := ddStream(t, interceptor.RTPHeaderExtension{URI: DependencyDescriptorURI, ID: 7})
	sendPictures(t, w)
	frames := map[uint16]bool{}
	for k, p := range *wire {
		dd := p.Header.GetExtension(7)
		if len(dd) < 3 {
			t.Fatalf("packet %d without a descriptor", k)
		}
		first, last := dd[0]&0x80 != 0, dd[0]&0x40 != 0
		var desc PayloadDescriptor
		if err := ParseVP9PayloadDescriptor(p.Payload, &desc); err != nil {
			t.Fatal(err)
		}
		if first != (desc.B == 1) || last != (desc.E == 1) {
			t.Fatalf("packet %d: descriptor start/end %v/%v, VP9 B/E %d/%d", k, first, last, desc.B, desc.E)
		}
		frames[binary.BigEndian.Uint16(dd[1:])] = true
		if k == 0 && (len(dd) <= 16 || p.Header.ExtensionProfile != rtp.ExtensionProfileTwoByte || dd[3]&0x80 == 0) {
			t.Fatalf("key frame's first packet: %d-byte descriptor without the structure", len(dd))
		}
		if k > 0 && len(dd) != 3 {
			t.Fatalf("packet %d: %d-byte descriptor, want the 3-byte template match", k, len(dd))
		}
	}
	if len(frames) != 12 {
		t.Fatalf("%d frame numbers for 4 pictures of 3 layers", len(frames))
	}

	// A retransmission carries the descriptor of the packet it repeats.
	media := (*wire)[5]
	rtx := append(binary.BigEndian.AppendUint16(nil, media.SequenceNumber), media.Payload...)
	if _, err := w.Write(&rtp.Header{Version: 2, SSRC: 2, SequenceNumber: 7}, rtx, nil); err != nil {
		t.Fatal(err)
	}
	last := (*wire)[len(*wire)-1]
	if !bytes.Equal(last.Header.GetExtension(7), media.Header.GetExtension(7)) {
		t.Fatal("retransmission without its packet's descriptor")
	}
}

func TestNoDependencyDescriptorUnlessNegotiated(t *testing.T) {
	w, wire := ddStream(t)
	sendPictures(t, w)
	for _, p := range *wire {
		if p.Header.Extension {
			t.Fatalf("extension %v added without negotiation", p.Header.GetExtensionIDs())
		}
	}
}
