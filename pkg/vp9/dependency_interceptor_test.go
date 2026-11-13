package vp9

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
	"testing"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
)

func ddStream(t *testing.T, exts ...interceptor.RTPHeaderExtension) (interceptor.RTPWriter, *[]rtp.Packet) {
	t.Helper()
	return ddLinkedStream(t, nil, exts...)
}

func ddLinkedStream(t *testing.T, link *DescriptorLink, exts ...interceptor.RTPHeaderExtension) (interceptor.RTPWriter, *[]rtp.Packet) {
	t.Helper()
	i, err := DependencyDescriptorFactory{Widths: []uint16{480, 960, 1920}, Heights: []uint16{270, 540, 1080}, Link: link}.NewInterceptor("")
	if err != nil {
		t.Fatal(err)
	}
	var wire []rtp.Packet
	var transportCC uint8
	for _, e := range exts {
		if e.URI == sdp.TransportCCURI {
			transportCC = uint8(e.ID)
		}
	}
	info := &interceptor.StreamInfo{SSRC: 1, SSRCRetransmission: 2, MimeType: "video/VP9", RTPHeaderExtensions: exts}
	w := i.BindLocalStream(info, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
		header := h.Clone()
		if transportCC != 0 {
			if err := header.SetExtension(transportCC, []byte{0, 0}); err != nil {
				return 0, err
			}
		}
		wire = append(wire, rtp.Packet{Header: header, Payload: append([]byte(nil), p...)})
		return len(p), nil
	}))
	return w, &wire
}

var (
	descriptorExtension  = interceptor.RTPHeaderExtension{URI: DependencyDescriptorURI, ID: 7}
	transportCCExtension = interceptor.RTPHeaderExtension{URI: sdp.TransportCCURI, ID: 5}
)

type sentPicture struct {
	tid    uint8
	layers int
	key    bool
	widths []uint16
}

func sendSequence(t *testing.T, w interceptor.RTPWriter, p *SVCPayloader, frameBytes int, pictures []sentPicture) [][]int {
	t.Helper()
	var first [][]int
	seq := uint16(100)
	for _, picture := range pictures {
		p.Config.NumSpatialLayers = picture.layers
		if picture.widths != nil {
			p.Config.Widths = picture.widths
			p.Config.Heights = nil
			for _, width := range picture.widths {
				p.Config.Heights = append(p.Config.Heights, width*9/16)
			}
		}
		var starts []int
		for sid := range uint8(picture.layers) {
			payloads := p.PayloadSVC(1200, bytes.Repeat([]byte{0x87}, frameBytes), SVCFrameInfo{SID: sid, TID: picture.tid, IsKeyframe: picture.key})
			for k, payload := range payloads {
				if k == 0 {
					starts = append(starts, int(seq-100))
				}
				h := &rtp.Header{Version: 2, SSRC: 1, SequenceNumber: seq, Marker: int(sid) == picture.layers-1 && k == len(payloads)-1}
				if _, err := w.Write(h, payload, nil); err != nil {
					t.Fatal(err)
				}
				seq++
			}
		}
		first = append(first, starts)
		p.AdvancePicture(picture.tid)
	}
	return first
}

type bitReader struct {
	b   []byte
	pos int
}

func (r *bitReader) read(n int) int {
	v := 0
	for range n {
		v = v<<1 | int(r.b[r.pos/8]>>(7-r.pos%8)&1)
		r.pos++
	}
	return v
}

func activeTargets(dd []byte) (uint32, bool) {
	if len(dd) <= 3 || dd[3]&0x80 != 0 || dd[3]&0x40 == 0 {
		return 0, false
	}
	r := &bitReader{b: dd, pos: 29}
	return uint32(r.read(9)), true
}

func attachedStructureID(dd []byte) (int, bool) {
	if len(dd) <= 3 || dd[3]&0x80 == 0 {
		return 0, false
	}
	r := &bitReader{b: dd, pos: 29}
	return r.read(6), true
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

func layerFrames(wire []rtp.Packet, starts [][]int) [][][]rtp.Packet {
	var flat []int
	for _, picture := range starts {
		flat = append(flat, picture...)
	}
	flat = append(flat, len(wire))
	var frames [][][]rtp.Packet
	k := 0
	for _, picture := range starts {
		var layers [][]rtp.Packet
		for range picture {
			layers = append(layers, wire[flat[k]:flat[k+1]])
			k++
		}
		frames = append(frames, layers)
	}
	return frames
}

func dataSizes(t *testing.T, packets []rtp.Packet) (data, total []int, descriptors []int) {
	t.Helper()
	for _, p := range packets {
		var d PayloadDescriptor
		if err := ParseVP9PayloadDescriptor(p.Payload, &d); err != nil {
			t.Fatal(err)
		}
		data = append(data, len(p.Payload)-d.ByteLength)
		total = append(total, p.Header.MarshalSize()+len(p.Payload))
		descriptors = append(descriptors, d.ByteLength)
	}
	return data, total, descriptors
}

func TestDescriptorPacketsSplitLikeChromium(t *testing.T) {
	link := &DescriptorLink{}
	w, wire := ddLinkedStream(t, link, descriptorExtension, transportCCExtension)
	p := newTestPayloader()
	p.Config.ConfiguredSpatialLayers = 3
	p.Config.Extensions = HeaderExtensions{TransportSequenceNumber: 2, DependencyDescriptor: link}
	starts := sendSequence(t, w, p, 3000, []sentPicture{{tid: 0, layers: 3, key: true}, {tid: 2, layers: 3}})
	frames := layerFrames(*wire, starts)
	for _, tc := range []struct {
		picture, sid int
		data, total  []int
	}{
		{0, 0, []int{927, 1036, 1037}, []int{1064, 1064, 1065}},
		{1, 1, []int{1000, 1000, 1000}, []int{1029, 1029, 1029}},
	} {
		data, total, _ := dataSizes(t, frames[tc.picture][tc.sid])
		if !slices.Equal(data, tc.data) || !slices.Equal(total, tc.total) {
			t.Fatalf("picture %d S%d: data %v in packets of %v bytes, want %v in %v", tc.picture, tc.sid, data, total, tc.data, tc.total)
		}
	}
}

func checkChromiumSplit(t *testing.T, frames [][][]rtp.Packet, frameBytes int) {
	t.Helper()
	for picture, layers := range frames {
		for sid, packets := range layers {
			data, total, descriptors := dataSizes(t, packets)
			if len(packets) < 2 {
				t.Fatalf("picture %d S%d in %d packet", picture, sid, len(packets))
			}
			first, last := packets[0].Header.MarshalSize(), packets[len(packets)-1].Header.MarshalSize()
			descriptor := descriptors[len(descriptors)-1]
			reduction := first - last + descriptors[0] - descriptor
			want := SplitAboutEqually(frameBytes, PayloadSizeLimits{MaxPayloadLen: 1198 - last - descriptor, FirstPacketReductionLen: reduction, SinglePacketReductionLen: reduction})
			if !slices.Equal(data, want) {
				t.Fatalf("picture %d S%d: %v, want %v from %d-byte first and %d-byte other headers", picture, sid, data, want, first, last)
			}
			for _, n := range total {
				if n > 1198 {
					t.Fatalf("picture %d S%d: %d-byte packet in %v", picture, sid, n, total)
				}
			}
		}
	}
}

func TestDescriptorPacketsFitWhenTheActiveTargetsChange(t *testing.T) {
	link := &DescriptorLink{}
	w, wire := ddLinkedStream(t, link, descriptorExtension, transportCCExtension)
	p := newTestPayloader()
	p.Config.ConfiguredSpatialLayers = 3
	p.Config.Extensions = HeaderExtensions{TransportSequenceNumber: 2, DependencyDescriptor: link}
	pictures := []sentPicture{{tid: 0, layers: 3, key: true}, {tid: 2, layers: 3}, {tid: 1, layers: 2}, {tid: 2, layers: 2}, {tid: 0, layers: 2}, {tid: 2, layers: 2}, {tid: 0, layers: 1, key: true}, {tid: 2, layers: 1}}
	frames := layerFrames(*wire, sendSequence(t, w, p, 2500, pictures))
	checkChromiumSplit(t, frames, 2500)
	if h := frames[2][0][0].Header.MarshalSize(); h != 28 {
		t.Fatalf("first packet with the active decode targets has a %d-byte header", h)
	}
	if h := frames[6][0][0].Header.MarshalSize(); h != 12+4+2+97+2+2+1 {
		t.Fatalf("key frame with one active layer: %d-byte header", h)
	}
}

func TestActiveDecodeTargetsOnTheFirstPictureWithoutTheLayer(t *testing.T) {
	pictures := []sentPicture{{tid: 0, layers: 3, key: true}, {tid: 2, layers: 3}, {tid: 1, layers: 2}, {tid: 2, layers: 2}, {tid: 0, layers: 2}, {tid: 2, layers: 2}}
	for _, linked := range []bool{false, true} {
		var link *DescriptorLink
		if linked {
			link = &DescriptorLink{}
		}
		w, wire := ddLinkedStream(t, link, descriptorExtension)
		p := newTestPayloader()
		p.Config.Extensions.DependencyDescriptor = link
		frames := layerFrames(*wire, sendSequence(t, w, p, 100, pictures))
		var carried []string
		for picture, layers := range frames {
			for sid, packets := range layers {
				if mask, ok := activeTargets(packets[0].Header.GetExtension(7)); ok {
					if mask != 0b000111111 {
						t.Fatalf("picture %d S%d: active decode targets %09b", picture, sid, mask)
					}
					carried = append(carried, fmt.Sprintf("%d/S%d", picture, sid))
				}
			}
		}
		want := []string{"2/S0", "2/S1", "3/S0", "3/S1", "4/S0"}
		if !linked {
			want = []string{"3/S0", "3/S1", "4/S0"}
		}
		if !slices.Equal(carried, want) {
			t.Fatalf("linked=%v: bitmask on %v, want %v", linked, carried, want)
		}
	}
}

func TestDescriptorFrameNumbersStartAtOne(t *testing.T) {
	w, wire := ddStream(t, descriptorExtension)
	sendPictures(t, w)
	if n := binary.BigEndian.Uint16((*wire)[0].Header.GetExtension(7)[1:]); n != 1 {
		t.Fatalf("first frame number %d", n)
	}
}

func TestDescriptorStructureFollowsTheLayerSizes(t *testing.T) {
	link := &DescriptorLink{}
	w, wire := ddLinkedStream(t, link, descriptorExtension)
	p := newTestPayloader()
	p.Config.Extensions.DependencyDescriptor = link
	small := []uint16{320, 640, 1280}
	pictures := []sentPicture{
		{tid: 0, layers: 3, key: true},
		{tid: 0, layers: 3, key: true},
		{tid: 0, layers: 2, key: true},
		{tid: 0, layers: 2, key: true, widths: small[:2]},
		{tid: 0, layers: 3, key: true, widths: small},
		{tid: 0, layers: 1, key: true, widths: []uint16{480, 960, 1920}},
	}
	resolutions := func(widths []uint16) [][2]int {
		var out [][2]int
		for _, w := range widths {
			out = append(out, [2]int{int(w), int(w) * 9 / 16})
		}
		return out
	}
	want := []struct {
		id          int
		resolutions [][2]int
	}{
		{0, [][2]int{{480, 270}, {960, 540}, {1920, 1080}}},
		{0, [][2]int{{480, 270}, {960, 540}, {1920, 1080}}},
		{0, [][2]int{{480, 270}, {960, 540}, {1920, 1080}}},
		{15, resolutions(small)},
		{15, resolutions(small)},
		{30, [][2]int{{480, 270}, {960, 540}, {1920, 1080}}},
	}
	for picture, sent := range pictures {
		n := len(*wire)
		sendSequence(t, w, p, 100, []sentPicture{sent})
		key := (*wire)[n].Header.GetExtension(7)
		id, ok := attachedStructureID(key)
		structure := link.stream.Load().structure
		if !ok || id != want[picture].id || structure.StructureID != id || !slices.Equal(structure.Resolutions, want[picture].resolutions) {
			t.Fatalf("key picture %d: structure %d (%v) with %v, want %d with %v", picture, id, ok, structure.Resolutions, want[picture].id, want[picture].resolutions)
		}
		for k, packet := range (*wire)[n:] {
			dd := packet.Header.GetExtension(7)
			if template := int(dd[0] & 0x3F); template < id || template >= id+15 {
				t.Fatalf("key picture %d packet %d: template id %d with structure %d", picture, k, template, id)
			}
		}
	}
}

func TestNoDescriptorOnPaddingOnlyPackets(t *testing.T) {
	w, wire := ddStream(t, descriptorExtension)
	sendPictures(t, w)
	for _, ssrc := range []uint32{1, 2} {
		if _, err := w.Write(&rtp.Header{Version: 2, SSRC: ssrc, SequenceNumber: 900, Padding: true, PaddingSize: 224}, nil, nil); err != nil {
			t.Fatal(err)
		}
		if last := (*wire)[len(*wire)-1]; last.Header.Extension {
			t.Fatalf("padding-only packet on SSRC %d with extensions %v", ssrc, last.Header.GetExtensionIDs())
		}
	}
}

func TestPayloaderWithoutNegotiatedDescriptor(t *testing.T) {
	link := &DescriptorLink{}
	w, wire := ddLinkedStream(t, link, transportCCExtension)
	if link.stream.Load() != nil {
		t.Fatal("link bound to a stream without the descriptor")
	}
	p := newTestPayloader()
	p.Config.Extensions = HeaderExtensions{TransportSequenceNumber: 2, DependencyDescriptor: link}
	frames := layerFrames(*wire, sendSequence(t, w, p, 3000, []sentPicture{{tid: 0, layers: 3, key: true}, {tid: 2, layers: 3}}))
	checkChromiumSplit(t, frames, 3000)
	for _, layers := range frames {
		for _, packets := range layers {
			for _, packet := range packets {
				if packet.Header.MarshalSize() != 20 || packet.Header.GetExtension(7) != nil {
					t.Fatalf("%d-byte header with extensions %v", packet.Header.MarshalSize(), packet.Header.GetExtensionIDs())
				}
			}
		}
	}
	if data, _, _ := dataSizes(t, frames[1][1]); !slices.Equal(data, []int{1000, 1000, 1000}) {
		t.Fatalf("3000-byte frame without the descriptor: %v", data)
	}
}

func TestLinkReleasedWhenTheStreamIsUnbound(t *testing.T) {
	link := &DescriptorLink{}
	i, err := DependencyDescriptorFactory{Link: link}.NewInterceptor("")
	if err != nil {
		t.Fatal(err)
	}
	info := &interceptor.StreamInfo{SSRC: 1, MimeType: "video/VP9", RTPHeaderExtensions: []interceptor.RTPHeaderExtension{descriptorExtension}}
	i.BindLocalStream(info, interceptor.RTPWriterFunc(func(*rtp.Header, []byte, interceptor.Attributes) (int, error) { return 0, nil }))
	if _, ok := link.sizes(0, 0, true, 3, nil, nil); !ok {
		t.Fatal("link not bound")
	}
	i.UnbindLocalStream(&interceptor.StreamInfo{SSRC: 9})
	if link.stream.Load() == nil {
		t.Fatal("another stream's unbind released the link")
	}
	i.UnbindLocalStream(info)
	if _, ok := link.sizes(0, 0, true, 3, nil, nil); ok {
		t.Fatal("link still bound")
	}
}

func TestStructureResolutions(t *testing.T) {
	current := [][2]int{{480, 270}, {960, 540}, {1440, 810}}
	for _, tc := range []struct {
		widths, heights []uint16
		want            [][2]int
	}{
		{[]uint16{480, 960}, []uint16{270, 540}, current},
		{[]uint16{480}, []uint16{270}, current},
		{nil, nil, current},
		{[]uint16{480, 960, 1920}, []uint16{270, 540, 1080}, [][2]int{{480, 270}, {960, 540}, {1920, 1080}}},
		{[]uint16{320, 640}, []uint16{180, 360}, [][2]int{{320, 180}, {640, 360}, {1280, 720}}},
		{[]uint16{320}, []uint16{180}, [][2]int{{320, 180}, {640, 360}, {1280, 720}}},
	} {
		if got := structureResolutions(current, tc.widths, tc.heights); !slices.Equal(got, tc.want) {
			t.Errorf("%v x %v: %v, want %v", tc.widths, tc.heights, got, tc.want)
		}
	}
}
