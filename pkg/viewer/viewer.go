package viewer

import (
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/rtcbench/rtcbench/pkg/gcc"
	"github.com/rtcbench/rtcbench/pkg/pcap"
	"github.com/rtcbench/rtcbench/pkg/tuning"
	"github.com/rtcbench/rtcbench/pkg/vp9"
	"github.com/rtcbench/rtcbench/pkg/vp9_stats"
)

const (
	// DefaultPacketsPerSample is the default number of packets between stats
	// samples; plugins may override it for their stream characteristics
	DefaultPacketsPerSample = 1000

	// DefaultTrackBufferSize is the byte buffer length for reading RTP packets
	// from a track. Shared across all plugins.
	DefaultTrackBufferSize = 1500

	// DefaultPLIMinIntervalNS is the minimum nanoseconds between PLI sends.
	// Shared across all plugins.
	DefaultPLIMinIntervalNS = 0

	rtxHeaderBytes = 2

	DefaultSampleInterval = time.Second
)

// Viewer connects to a conference and receives 1 VP9 video stream
type Viewer struct {
	track interface {
		Read([]byte) (int, interceptor.Attributes, error)
		SSRC() webrtc.SSRC
		RtxSSRC() webrtc.SSRC
		SetReadDeadline(time.Time) error
	}
	receiver    *webrtc.RTPReceiver
	input       chan<- vp9_stats.VideoQualitySample
	nickname    string
	config      Config
	ivf         *vp9.IvfSegmenter
	pcap        *pcap.Writer
	pub         *vp9_stats.Publisher
	rtcpTracker *vp9_stats.RTCPTracker
	onFrameLost func(nowNano int64)
}

type Config struct {
	PacketsPerSample  int    `json:"packets_per_sample"`
	VP9RTPPayloadType int    `json:"vp9_rtp_payload_type"`
	TrackBufferSize   int    `json:"track_buffer_size"`
	StatsBufferSize   int    `json:"stats_buffer_size"`
	PacketCaptureDir  string `json:"packet_capture_dir"` // if non-empty, write pcap file here

	SampleInterval time.Duration `json:"sample_interval"`

	Receiver *tuning.Receiver `json:"-"`
}

func (c *Config) receiver() tuning.Receiver {
	if c.Receiver != nil {
		return *c.Receiver
	}
	return tuning.Default().Receiver
}

func (c *Config) verify() error {
	if c.SampleInterval < 0 {
		return fmt.Errorf("invalid config: SampleInterval (%v) must be >= 0", c.SampleInterval)
	}
	if c.VP9RTPPayloadType < 0 || c.VP9RTPPayloadType > 255 {
		return fmt.Errorf("invalid config: VP9RTPPayloadType (%d) out of range [0..255]",
			c.VP9RTPPayloadType)
	}
	if c.TrackBufferSize < 100 || c.TrackBufferSize > 10_000 { // TODO artificial limit
		return fmt.Errorf("invalid config: TrackBufferSize (%d) out of range [100..10000]", c.TrackBufferSize)
	}
	if c.StatsBufferSize < 64 || c.StatsBufferSize > 4096 {
		return fmt.Errorf("invalid config: StatsBufferSize (%d) out of range [64..4096]", c.StatsBufferSize)
	}
	return nil
}

func newViewer(
	track *webrtc.TrackRemote,
	receiver *webrtc.RTPReceiver,
	input chan<- vp9_stats.VideoQualitySample,
	nickname string,
	config *Config,
	ivf *vp9.IvfSegmenter,
	pub *vp9_stats.Publisher,
	rtcpTracker *vp9_stats.RTCPTracker,
	onFrameLost func(nowNano int64),
) (*Viewer, error) {
	if err := config.verify(); err != nil {
		return nil, err
	}
	v := &Viewer{
		track:       track,
		receiver:    receiver,
		input:       input,
		nickname:    nickname,
		config:      *config,
		ivf:         ivf,
		pub:         pub,
		rtcpTracker: rtcpTracker,
		onFrameLost: onFrameLost,
	}
	if config.PacketCaptureDir != "" {
		trackNickname := fmt.Sprintf("%s[%d]", nickname, track.SSRC())
		pcapPath := filepath.Join(config.PacketCaptureDir, trackNickname+".pcap")
		pw, err := pcap.New(pcapPath)
		if err != nil {
			return nil, fmt.Errorf("pcap writer: %w", err)
		}
		v.pcap = pw
	}
	return v, nil
}

func (v *Viewer) run(done <-chan struct{}) error {
	if v.ivf != nil {
		defer func() {
			_ = v.ivf.Close()
		}()
	}

	// Each incoming track has a unique SSRC; qualify the nickname so that a
	// receiver bot with multiple incoming streams produces a separate metrics
	// entry per stream rather than overwriting a single entry.
	trackNickname := fmt.Sprintf("%s[%d]", v.nickname, v.track.SSRC())

	var (
		pkt rtp.Packet
		buf = make([]byte, v.config.TrackBufferSize)
		raw []byte
		n   int
		seq uint16 = 0

		clientReadTime int64

		vp9RTPPayloadType = v.config.VP9RTPPayloadType
		vp9PayloadDesc    vp9.PayloadDescriptor
		receiverTuning    = v.config.receiver()
		vp9FrameStats     = vp9_stats.NewTunedFrameStatistics(v.config.StatsBufferSize, receiverTuning)
		vp9QualitySample  vp9_stats.VideoQualitySample

		packetsInSample  int
		packetsPerSample = v.config.PacketsPerSample

		sampleIntervalUS = v.config.SampleInterval.Microseconds()
		lastSampleTime   int64

		err error
	)

	if v.onFrameLost != nil {
		vp9FrameStats.SetOnFrameLost(v.onFrameLost)
	}

	publishSample := func() {
		packetsInSample = 0
		lastSampleTime = clientReadTime
		vp9FrameStats.TakeSample(&vp9QualitySample)
		vp9QualitySample.Nickname = trackNickname
		if v.rtcpTracker != nil {
			vp9QualitySample.RTCP = v.rtcpTracker.Snapshot()
		}
		select {
		case v.input <- vp9QualitySample:
			vp9FrameStats.EndSample()
		default:
			v.pub.IncrError(vp9_stats.ErrViewerInputChannelID)
		}
	}

loop:
	for {
		select {
		case <-done:
			err = nil
			break loop
		default:
		}
		if err = v.track.SetReadDeadline(time.Now().Add(receiverTuning.TimerInterval)); err != nil {
			break loop
		}
		var attributes interceptor.Attributes
		n, attributes, err = v.track.Read(buf)
		clientReadTime = time.Now().UnixMicro()

		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			select {
			case <-done:
				err = nil
				break loop
			default:
			}
			var timeout net.Error
			if errors.As(err, &timeout) && timeout.Timeout() {
				vp9FrameStats.Tick(clientReadTime)
				if lastSampleTime != 0 && sampleIntervalUS > 0 && clientReadTime-lastSampleTime >= sampleIntervalUS {
					publishSample()
				}
				continue
			}
			v.pub.IncrError(vp9_stats.ErrViewerReadFromTrackID)
			break loop
		}

		raw = buf[:n]

		if v.pcap != nil {
			if err = v.pcap.WritePacket(raw, time.UnixMicro(clientReadTime)); err != nil {
				v.pub.IncrError(vp9_stats.ErrViewerPcapWriteID)
			}
		}

		if err = pkt.Unmarshal(raw); err != nil {
			v.pub.IncrError(vp9_stats.ErrViewerUnmarshalPacketID)
			continue
		}
		gcc.ObserveNACKRepair(attributes, pkt.SSRC, pkt.SequenceNumber, uint32(v.track.RtxSSRC()))
		_, recovered := attributes[webrtc.AttributeRtxSsrc]
		payloadBytes := len(pkt.Payload)
		if recovered {
			payloadBytes += rtxHeaderBytes
		}

		if seq != 0 && pkt.SequenceNumber != seq+1 {
			v.pub.IncrError(vp9_stats.ErrViewerSeqNoJumpID)
			// fall-through
		}

		seq = pkt.SequenceNumber

		if int(pkt.PayloadType) != vp9RTPPayloadType || len(pkt.Payload) == 0 {
			vp9FrameStats.AcceptBytes(clientReadTime, payloadBytes)
			vp9FrameStats.Tick(clientReadTime)
			if lastSampleTime != 0 && sampleIntervalUS > 0 && clientReadTime-lastSampleTime >= sampleIntervalUS {
				publishSample()
			}
			continue
		}

		if err = vp9.ParseVP9PayloadDescriptor(pkt.Payload, &vp9PayloadDesc); err != nil {
			v.pub.IncrError(vp9_stats.ErrViewerParseVP9PayloadID)
			vp9FrameStats.AcceptBytes(clientReadTime, payloadBytes)
			continue
		}
		packetsInSample++
		if lastSampleTime == 0 {
			lastSampleTime = clientReadTime
		}

		if recovered {
			vp9FrameStats.AcceptRecoveredPacket(clientReadTime, pkt.SequenceNumber, pkt.Timestamp, payloadBytes, &vp9PayloadDesc, pkt.Marker)
		} else {
			vp9FrameStats.AcceptPacket(clientReadTime, pkt.SequenceNumber, pkt.Timestamp, payloadBytes, &vp9PayloadDesc, pkt.Marker)
		}

		// TODO: map[uint32]*vp9.IvfSegmenter to split by SSRC
		if v.ivf != nil {
			if err = v.ivf.Push(pkt.Payload, pkt.Timestamp, &vp9PayloadDesc); err != nil {
				v.pub.IncrError(vp9_stats.ErrViewerIVFSegmenterFailed)
				continue
			}
		}

		intervalElapsed := sampleIntervalUS > 0 && clientReadTime-lastSampleTime >= sampleIntervalUS
		if packetsInSample >= packetsPerSample || intervalElapsed {
			publishSample()
		}
	}

	if err != nil {
		return errors.Join(err, fmt.Errorf("total viewer errs: %v", v.pub.Errors()))
	}

	return nil
}

func (v *Viewer) stop() {
	if v.receiver != nil {
		_ = v.receiver.Stop()
	}
	if v.pcap != nil {
		_ = v.pcap.Close()
	}
}
