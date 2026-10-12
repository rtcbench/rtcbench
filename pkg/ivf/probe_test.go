package ivf

import (
	"errors"
	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"time"
)

type probeWirePacket struct {
	at      time.Time
	header  rtp.Header
	media   bool
	payload []byte
}

type probeTrackContext struct{ packets chan probeWirePacket }

func (p *probeTrackContext) CodecParameters() []webrtc.RTPCodecParameters {
	return []webrtc.RTPCodecParameters{{RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP9, ClockRate: 90000}, PayloadType: 98}}
}
func (*probeTrackContext) HeaderExtensions() []webrtc.RTPHeaderExtensionParameter { return nil }
func (*probeTrackContext) SSRC() webrtc.SSRC                                      { return 1 }
func (*probeTrackContext) SSRCRetransmission() webrtc.SSRC                        { return 0 }
func (*probeTrackContext) SSRCForwardErrorCorrection() webrtc.SSRC                { return 0 }
func (p *probeTrackContext) WriteStream() webrtc.TrackLocalWriter                 { return p }
func (*probeTrackContext) ID() string                                             { return "probe-test" }
func (*probeTrackContext) RTCPReader() interceptor.RTCPReader                     { return nil }
func (*probeTrackContext) Write([]byte) (int, error) {
	return 0, errors.New("unexpected raw RTP write")
}
func (p *probeTrackContext) WriteRTP(header *rtp.Header, payload []byte) (int, error) {
	p.packets <- probeWirePacket{time.Now(), *header, len(payload) > 0, append([]byte(nil), payload...)}
	return header.MarshalSize() + len(payload) + int(header.PaddingSize), nil
}
