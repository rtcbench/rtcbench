package gcc

import (
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
)

const nackRepairAttribute = "rtcbench_nack_repair"

type NACKRepairFactory struct{}

const nackRepairHistory = 1024

type repairedStream struct {
	rtxSSRC uint32
	latest  uint16
	seen    bool
	packets map[uint16]struct{}
	swept   time.Time
}

type nackRepairInterceptor struct {
	interceptor.NoOp
	mu      sync.Mutex
	streams map[uint32]*repairedStream
	closed  bool
}

func (NACKRepairFactory) NewInterceptor(string) (interceptor.Interceptor, error) {
	return &nackRepairInterceptor{streams: make(map[uint32]*repairedStream)}, nil
}

func ObserveNACKRepair(attrs interceptor.Attributes, ssrc uint32, sequence uint16, rtxSSRC ...uint32) {
	r, ok := attrs[nackRepairAttribute].(*nackRepairInterceptor)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	stream := r.streams[ssrc]
	if stream == nil {
		stream = &repairedStream{packets: make(map[uint16]struct{})}
		r.streams[ssrc] = stream
	}
	if len(rtxSSRC) > 0 && rtxSSRC[0] != 0 {
		stream.rtxSSRC = rtxSSRC[0]
	}
	value, repaired := attrs[webrtc.AttributeRtxSsrc]
	if repairSSRC, ok := value.(uint32); ok && repairSSRC != 0 {
		stream.rtxSSRC = repairSSRC
	}
	if !stream.seen || uint16(sequence-stream.latest) < 0x8000 {
		stream.latest, stream.seen = sequence, true
	}
	now := time.Now()
	if now.Sub(stream.swept) >= 200*time.Millisecond {
		for seq := range stream.packets {
			if age := uint16(stream.latest - seq); age > nackRepairHistory && age < 0x8000 {
				delete(stream.packets, seq)
			}
		}
		stream.swept = now
	}
	if !repaired {
		return
	}
	if _, exists := stream.packets[sequence]; !exists && len(stream.packets) >= nackRepairHistory {
		var oldest, oldestAge uint16
		for seq := range stream.packets {
			if age := uint16(stream.latest - seq); age >= oldestAge {
				oldest, oldestAge = seq, age
			}
		}
		delete(stream.packets, oldest)
	}
	stream.packets[sequence] = struct{}{}
}

func (r *nackRepairInterceptor) BindRemoteStream(_ *interceptor.StreamInfo, reader interceptor.RTPReader) interceptor.RTPReader {
	return interceptor.RTPReaderFunc(func(buf []byte, attrs interceptor.Attributes) (int, interceptor.Attributes, error) {
		n, attrs, err := reader.Read(buf, attrs)
		if err == nil {
			if attrs == nil {
				attrs = make(interceptor.Attributes)
			}
			attrs[nackRepairAttribute] = r
		}
		return n, attrs, err
	})
}

func (r *nackRepairInterceptor) BindRTCPWriter(writer interceptor.RTCPWriter) interceptor.RTCPWriter {
	return interceptor.RTCPWriterFunc(func(packets []rtcp.Packet, attrs interceptor.Attributes) (int, error) {
		filtered := make([]rtcp.Packet, 0, len(packets))
		r.mu.Lock()
		for _, packet := range packets {
			if feedback, ok := packet.(*rtcp.TransportLayerCC); ok {
				for mediaSSRC, stream := range r.streams {
					if stream.rtxSSRC != 0 && feedback.MediaSSRC == stream.rtxSSRC {
						copy := *feedback
						copy.MediaSSRC = mediaSSRC
						packet = &copy
						break
					}
				}
			}
			nack, ok := packet.(*rtcp.TransportLayerNack)
			if ok && r.isRepairSSRC(nack.MediaSSRC) {
				continue
			}
			if !ok || r.streams[nack.MediaSSRC] == nil {
				filtered = append(filtered, packet)
				continue
			}
			stream := r.streams[nack.MediaSSRC]
			var missing []uint16
			for _, pair := range nack.Nacks {
				pair.Range(func(sequence uint16) bool {
					if _, repaired := stream.packets[sequence]; !repaired {
						missing = append(missing, sequence)
					}
					return true
				})
			}
			if len(missing) > 0 {
				copy := *nack
				copy.Nacks = rtcp.NackPairsFromSequenceNumbers(missing)
				filtered = append(filtered, &copy)
			}
		}
		r.mu.Unlock()
		if len(filtered) == 0 {
			return 0, nil
		}
		return writer.Write(filtered, attrs)
	})
}

func (r *nackRepairInterceptor) isRepairSSRC(ssrc uint32) bool {
	if ssrc == 0 || r.streams[ssrc] != nil {
		return false
	}
	for _, stream := range r.streams {
		if stream.rtxSSRC == ssrc {
			return true
		}
	}
	return false
}

func (r *nackRepairInterceptor) UnbindRemoteStream(info *interceptor.StreamInfo) {
	r.mu.Lock()
	delete(r.streams, info.SSRC)
	for _, stream := range r.streams {
		if stream.rtxSSRC == info.SSRC {
			stream.rtxSSRC = 0
		}
	}
	r.mu.Unlock()
}

func (r *nackRepairInterceptor) Close() error {
	r.mu.Lock()
	r.closed = true
	clear(r.streams)
	r.mu.Unlock()
	return nil
}
