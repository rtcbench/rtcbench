package tuning

import "time"

type WebRTC struct {
	BandwidthEstimation BandwidthEstimation `yaml:"bandwidthEstimation"`
	Pacing              Pacing              `yaml:"pacing"`
	Retransmission      Retransmission      `yaml:"retransmission"`
	Padding             Padding             `yaml:"padding"`
	Keyframes           Keyframes           `yaml:"keyframes"`
	Layers              Layers              `yaml:"layers"`
	Encoder             Encoder             `yaml:"encoder"`
	Receiver            Receiver            `yaml:"receiver"`
}

type BandwidthEstimation struct {
	StartBitrateKbps int           `yaml:"startBitrateKbps"`
	MinBitrateKbps   int           `yaml:"minBitrateKbps"`
	MaxBitrateKbps   int           `yaml:"maxBitrateKbps"`
	InitialRTT       time.Duration `yaml:"initialRTT"`
	FeedbackHistory  time.Duration `yaml:"feedbackHistory"`
	ThroughputWindow time.Duration `yaml:"throughputWindow"`
	InterArrival     InterArrival  `yaml:"interArrival"`
	Trendline        Trendline     `yaml:"trendline"`
	AIMD             AIMD          `yaml:"aimd"`
	Loss             Loss          `yaml:"loss"`
}

type InterArrival struct {
	SendTimeGroupLength        time.Duration `yaml:"sendTimeGroupLength"`
	BurstDeltaThreshold        time.Duration `yaml:"burstDeltaThreshold"`
	MaxBurstDuration           time.Duration `yaml:"maxBurstDuration"`
	ArrivalTimeOffsetThreshold time.Duration `yaml:"arrivalTimeOffsetThreshold"`
}

type Trendline struct {
	WindowSize             int           `yaml:"windowSize"`
	SmoothingCoefficient   float64       `yaml:"smoothingCoefficient"`
	ThresholdGain          float64       `yaml:"thresholdGain"`
	MinNumDeltas           int           `yaml:"minNumDeltas"`
	OverusingTimeThreshold time.Duration `yaml:"overusingTimeThreshold"`
	InitialThresholdMs     float64       `yaml:"initialThresholdMs"`
	ThresholdUpGain        float64       `yaml:"thresholdUpGain"`
	ThresholdDownGain      float64       `yaml:"thresholdDownGain"`
	MaxAdaptOffsetMs       float64       `yaml:"maxAdaptOffsetMs"`
	MinThresholdMs         float64       `yaml:"minThresholdMs"`
	MaxThresholdMs         float64       `yaml:"maxThresholdMs"`
}

type AIMD struct {
	IncreasePerSecond           float64       `yaml:"increasePerSecond"`
	MinIncreaseKbps             float64       `yaml:"minIncreaseKbps"`
	NearCapacityRatio           float64       `yaml:"nearCapacityRatio"`
	NearCapacityPacketBytes     int           `yaml:"nearCapacityPacketBytes"`
	NearCapacityFrameRate       float64       `yaml:"nearCapacityFrameRate"`
	ResponseTimeOffset          time.Duration `yaml:"responseTimeOffset"`
	MinNearCapacityIncreaseKbps float64       `yaml:"minNearCapacityIncreaseKbps"`
	ThroughputLimitFactor       float64       `yaml:"throughputLimitFactor"`
	ThroughputLimitOffsetKbps   float64       `yaml:"throughputLimitOffsetKbps"`
	Beta                        float64       `yaml:"beta"`
	MinDecreaseInterval         time.Duration `yaml:"minDecreaseInterval"`
	CapacityDeviations          float64       `yaml:"capacityDeviations"`
	CapacityMinDeviation        float64       `yaml:"capacityMinDeviation"`
	StaleCapacityAfter          time.Duration `yaml:"staleCapacityAfter"`
	ApplicationLimitedRatio     float64       `yaml:"applicationLimitedRatio"`
}

type Loss struct {
	Window                   time.Duration `yaml:"window"`
	DecreaseThresholdPercent float64       `yaml:"decreaseThresholdPercent"`
	DecreaseFactor           float64       `yaml:"decreaseFactor"`
}

type Pacing struct {
	Factor        float64       `yaml:"factor"`
	BurstInterval time.Duration `yaml:"burstInterval"`
	MaxBurstBytes int           `yaml:"maxBurstBytes"`
	MaxDebt       time.Duration `yaml:"maxDebt"`
	MaxQueueTime  time.Duration `yaml:"maxQueueTime"`
}

type Retransmission struct {
	MaxNacksPerPacket int           `yaml:"maxNacksPerPacket"`
	ResendRTTMargin   time.Duration `yaml:"resendRTTMargin"`
}

type Padding struct {
	Enabled                bool    `yaml:"enabled"`
	PadUpToFactor          float64 `yaml:"padUpToFactor"`
	MinPayloadPaddingBytes int     `yaml:"minPayloadPaddingBytes"`
	MaxPaddingSizeFactor   float64 `yaml:"maxPaddingSizeFactor"`
	PaddingPacketBytes     int     `yaml:"paddingPacketBytes"`
}

type Keyframes struct {
	MinInterval time.Duration `yaml:"minInterval"`
}

type Layers struct {
	Hysteresis           float64 `yaml:"hysteresis"`
	SpatialRateScaling   float64 `yaml:"spatialRateScaling"`
	DependencyDescriptor bool    `yaml:"dependencyDescriptor"`
}

type Encoder struct {
	PacketOverheadBytes    int           `yaml:"packetOverheadBytes"`
	MaxRetransmissionShare float64       `yaml:"maxRetransmissionShare"`
	OvershootWindow        time.Duration `yaml:"overshootWindow"`
	LayoutChangeFrames     int           `yaml:"layoutChangeFrames"`
	LayoutChangeFactor     float64       `yaml:"layoutChangeFactor"`
	FrameDropper           FrameDropper  `yaml:"frameDropper"`
	QualityScaler          QualityScaler `yaml:"qualityScaler"`
}

type FrameDropper struct {
	InitialBuffer        time.Duration `yaml:"initialBuffer"`
	OptimalBuffer        time.Duration `yaml:"optimalBuffer"`
	MaxBuffer            time.Duration `yaml:"maxBuffer"`
	DropThresholdPercent float64       `yaml:"dropThresholdPercent"`
}

type QualityScaler struct {
	LowQP             int           `yaml:"lowQP"`
	HighQP            int           `yaml:"highQP"`
	CheckPeriod       time.Duration `yaml:"checkPeriod"`
	SlowerCheckFactor float64       `yaml:"slowerCheckFactor"`
	MinFrames         int           `yaml:"minFrames"`
	DropPercent       int           `yaml:"dropPercent"`
	FastAlpha         float64       `yaml:"fastAlpha"`
	SlowAlpha         float64       `yaml:"slowAlpha"`
}

type Receiver struct {
	KeyframeRequest    KeyframeRequest `yaml:"keyframeRequest"`
	ReorderHold        time.Duration   `yaml:"reorderHold"`
	MaxPendingPictures int             `yaml:"maxPendingPictures"`
	TimerInterval      time.Duration   `yaml:"timerInterval"`
}

type KeyframeRequest struct {
	StartupWait       time.Duration `yaml:"startupWait"`
	StallWait         time.Duration `yaml:"stallWait"`
	RetryInterval     time.Duration `yaml:"retryInterval"`
	InactivityTimeout time.Duration `yaml:"inactivityTimeout"`
}

func Default() WebRTC {
	return WebRTC{
		BandwidthEstimation: BandwidthEstimation{
			MinBitrateKbps:   100,
			InitialRTT:       200 * time.Millisecond,
			FeedbackHistory:  10 * time.Second,
			ThroughputWindow: 500 * time.Millisecond,
			InterArrival: InterArrival{
				SendTimeGroupLength:        5 * time.Millisecond,
				BurstDeltaThreshold:        5 * time.Millisecond,
				MaxBurstDuration:           100 * time.Millisecond,
				ArrivalTimeOffsetThreshold: 3 * time.Second,
			},
			Trendline: Trendline{
				WindowSize:             20,
				SmoothingCoefficient:   0.9,
				ThresholdGain:          4,
				MinNumDeltas:           60,
				OverusingTimeThreshold: 10 * time.Millisecond,
				InitialThresholdMs:     12.5,
				ThresholdUpGain:        0.0087,
				ThresholdDownGain:      0.039,
				MaxAdaptOffsetMs:       15,
				MinThresholdMs:         6,
				MaxThresholdMs:         600,
			},
			AIMD: AIMD{
				IncreasePerSecond:           1.08,
				MinIncreaseKbps:             1,
				NearCapacityRatio:           0.8,
				NearCapacityPacketBytes:     1200,
				NearCapacityFrameRate:       30,
				ResponseTimeOffset:          100 * time.Millisecond,
				MinNearCapacityIncreaseKbps: 4,
				ThroughputLimitFactor:       1.5,
				ThroughputLimitOffsetKbps:   10,
				Beta:                        0.85,
				MinDecreaseInterval:         200 * time.Millisecond,
				CapacityDeviations:          3,
				CapacityMinDeviation:        0.4,
				StaleCapacityAfter:          5 * time.Second,
				ApplicationLimitedRatio:     0.7,
			},
			Loss: Loss{
				Window:                   500 * time.Millisecond,
				DecreaseThresholdPercent: 10,
				DecreaseFactor:           0.5,
			},
		},
		Pacing: Pacing{
			Factor:        1.1,
			BurstInterval: 40 * time.Millisecond,
			MaxBurstBytes: 63_000,
			MaxDebt:       500 * time.Millisecond,
			MaxQueueTime:  2 * time.Second,
		},
		Retransmission: Retransmission{
			MaxNacksPerPacket: 10,
			ResendRTTMargin:   5 * time.Millisecond,
		},
		Padding: Padding{
			Enabled:                true,
			PadUpToFactor:          1.2,
			MinPayloadPaddingBytes: 50,
			MaxPaddingSizeFactor:   3,
			PaddingPacketBytes:     224,
		},
		Keyframes: Keyframes{
			MinInterval: 300 * time.Millisecond,
		},
		Layers: Layers{
			Hysteresis:           1.2,
			SpatialRateScaling:   0.55,
			DependencyDescriptor: true,
		},
		Encoder: Encoder{
			PacketOverheadBytes:    12 + 8 + 10 + 28,
			MaxRetransmissionShare: 0.5,
			OvershootWindow:        3 * time.Second,
			LayoutChangeFrames:     30,
			LayoutChangeFactor:     1.2,
			FrameDropper: FrameDropper{
				InitialBuffer:        500 * time.Millisecond,
				OptimalBuffer:        600 * time.Millisecond,
				MaxBuffer:            1000 * time.Millisecond,
				DropThresholdPercent: 30,
			},
			QualityScaler: QualityScaler{
				LowQP:             149,
				HighQP:            205,
				CheckPeriod:       2 * time.Second,
				SlowerCheckFactor: 2.5,
				MinFrames:         60,
				DropPercent:       60,
				FastAlpha:         0.9995,
				SlowAlpha:         0.9999,
			},
		},
		Receiver: Receiver{
			KeyframeRequest: KeyframeRequest{
				StartupWait:       200 * time.Millisecond,
				StallWait:         3 * time.Second,
				RetryInterval:     200 * time.Millisecond,
				InactivityTimeout: 5 * time.Second,
			},
			ReorderHold:        200 * time.Millisecond,
			MaxPendingPictures: 32,
			TimerInterval:      200 * time.Millisecond,
		},
	}
}

func OrDefault(t *WebRTC) *WebRTC {
	if t != nil {
		return t
	}
	d := Default()
	return &d
}

func (b BandwidthEstimation) Bounds(contentBps int) (start, minimum, maximum int) {
	start = contentBps
	if b.StartBitrateKbps > 0 {
		start = b.StartBitrateKbps * 1000
	}
	minimum = b.MinBitrateKbps * 1000
	switch {
	case b.MaxBitrateKbps > 0:
		maximum = b.MaxBitrateKbps * 1000
	case contentBps <= 0:
		maximum = 50_000_000
	default:
		maximum = contentBps*3/2 + 10_000
	}
	return start, minimum, max(maximum, minimum)
}
