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
	Throughput       Throughput    `yaml:"throughput"`
	InterArrival     InterArrival  `yaml:"interArrival"`
	Trendline        Trendline     `yaml:"trendline"`
	AIMD             AIMD          `yaml:"aimd"`
	Loss             Loss          `yaml:"loss"`
	LossBased        LossBased     `yaml:"lossBased"`
	Probing          Probing       `yaml:"probing"`
}

type Throughput struct {
	WindowPackets     int           `yaml:"windowPackets"`
	MaxWindowPackets  int           `yaml:"maxWindowPackets"`
	MinWindowDuration time.Duration `yaml:"minWindowDuration"`
	MaxWindowDuration time.Duration `yaml:"maxWindowDuration"`
	RequiredPackets   int           `yaml:"requiredPackets"`
}

type InterArrival struct {
	SendTimeGroupLength        time.Duration `yaml:"sendTimeGroupLength"`
	BurstDeltaThreshold        time.Duration `yaml:"burstDeltaThreshold"`
	MaxBurstDuration           time.Duration `yaml:"maxBurstDuration"`
	ArrivalTimeOffsetThreshold time.Duration `yaml:"arrivalTimeOffsetThreshold"`
	ReorderedResetThreshold    int           `yaml:"reorderedResetThreshold"`
	StreamTimeout              time.Duration `yaml:"streamTimeout"`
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
	DecreaseOffsetKbps          float64       `yaml:"decreaseOffsetKbps"`
	MinReductionInterval        time.Duration `yaml:"minReductionInterval"`
	MaxReductionInterval        time.Duration `yaml:"maxReductionInterval"`
	CapacityDeviations          float64       `yaml:"capacityDeviations"`
	CapacityMinDeviation        float64       `yaml:"capacityMinDeviation"`
	CapacityMaxDeviation        float64       `yaml:"capacityMaxDeviation"`
	CapacitySampleWeight        float64       `yaml:"capacitySampleWeight"`
	StaleCapacityAfter          time.Duration `yaml:"staleCapacityAfter"`
	ApplicationLimitedRatio     float64       `yaml:"applicationLimitedRatio"`
	ApplicationLimitedWindow    time.Duration `yaml:"applicationLimitedWindow"`
}

type Loss struct {
	MinPackets               int           `yaml:"minPackets"`
	IncreaseThresholdPercent float64       `yaml:"increaseThresholdPercent"`
	DecreaseThresholdPercent float64       `yaml:"decreaseThresholdPercent"`
	DecreaseFactor           float64       `yaml:"decreaseFactor"`
	DecreaseInterval         time.Duration `yaml:"decreaseInterval"`
}

type LossBased struct {
	Enabled                                bool          `yaml:"enabled"`
	InstantUpperBoundBwBalanceKbps         float64       `yaml:"instantUpperBoundBwBalanceKbps"`
	InstantUpperBoundLossOffset            float64       `yaml:"instantUpperBoundLossOffset"`
	InherentLossUpperBoundBwBalanceKbps    float64       `yaml:"inherentLossUpperBoundBwBalanceKbps"`
	LossThresholdOfHighBandwidthPreference float64       `yaml:"lossThresholdOfHighBandwidthPreference"`
	UseByteLossRate                        bool          `yaml:"useByteLossRate"`
	ObservationDurationLowerBound          time.Duration `yaml:"observationDurationLowerBound"`
	ObservationWindowSize                  int           `yaml:"observationWindowSize"`
	MinNumObservations                     int           `yaml:"minNumObservations"`
	BwRampupUpperBoundFactor               float64       `yaml:"bwRampupUpperBoundFactor"`
	BwRampupUpperBoundInHoldFactor         float64       `yaml:"bwRampupUpperBoundInHoldFactor"`
	BwRampupUpperBoundHoldThreshold        float64       `yaml:"bwRampupUpperBoundHoldThreshold"`
	BoundBestCandidate                     bool          `yaml:"boundBestCandidate"`
	UseInStartPhase                        bool          `yaml:"useInStartPhase"`
	LowerBoundByAckedRateFactor            float64       `yaml:"lowerBoundByAckedRateFactor"`
	HoldDurationFactor                     float64       `yaml:"holdDurationFactor"`
	PaddingDuration                        time.Duration `yaml:"paddingDuration"`
}

type Probing struct {
	Enabled                                bool          `yaml:"enabled"`
	FirstExponentialProbeScale             float64       `yaml:"firstExponentialProbeScale"`
	SecondExponentialProbeScale            float64       `yaml:"secondExponentialProbeScale"`
	FurtherExponentialProbeScale           float64       `yaml:"furtherExponentialProbeScale"`
	FurtherProbeThreshold                  float64       `yaml:"furtherProbeThreshold"`
	AbortFurtherProbeIfMaxLowerThanCurrent bool          `yaml:"abortFurtherProbeIfMaxLowerThanCurrent"`
	PeriodicALRProbing                     bool          `yaml:"periodicAlrProbing"`
	ALRProbingInterval                     time.Duration `yaml:"alrProbingInterval"`
	ALRProbeScale                          float64       `yaml:"alrProbeScale"`
	ProbeOnMaxAllocatedBitrateChange       bool          `yaml:"probeOnMaxAllocatedBitrateChange"`
	FirstAllocationProbeScale              float64       `yaml:"firstAllocationProbeScale"`
	SecondAllocationProbeScale             float64       `yaml:"secondAllocationProbeScale"`
	AllocationProbeLimitByCurrentScale     float64       `yaml:"allocationProbeLimitByCurrentScale"`
	MinProbePacketsSent                    int           `yaml:"minProbePacketsSent"`
	MinProbeDuration                       time.Duration `yaml:"minProbeDuration"`
	MinProbeDelta                          time.Duration `yaml:"minProbeDelta"`
	LossLimitedProbeScale                  float64       `yaml:"lossLimitedProbeScale"`
	SkipIfEstimateLargerThanFractionOfMax  float64       `yaml:"skipIfEstimateLargerThanFractionOfMax"`
	SkipProbeMaxAllocatedScale             float64       `yaml:"skipProbeMaxAllocatedScale"`
	MaxProbingBitrateKbps                  int           `yaml:"maxProbingBitrateKbps"`
	MaxProbeDelay                          time.Duration `yaml:"maxProbeDelay"`
	MinPacketSizeBytes                     int           `yaml:"minPacketSizeBytes"`
}

type Pacing struct {
	Factor          float64       `yaml:"factor"`
	BurstInterval   time.Duration `yaml:"burstInterval"`
	MaxBurstBytes   int           `yaml:"maxBurstBytes"`
	MaxDebt         time.Duration `yaml:"maxDebt"`
	MaxQueueTime    time.Duration `yaml:"maxQueueTime"`
	PaddingDuration time.Duration `yaml:"paddingDuration"`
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
	KeyPictureInflation    bool          `yaml:"keyPictureInflation"`
	DegradationPreference  string        `yaml:"degradationPreference"`
	FrameDropper           FrameDropper  `yaml:"frameDropper"`
	QualityScaler          QualityScaler `yaml:"qualityScaler"`
}

const (
	MaintainFramerate              = "maintain-framerate"
	MaintainResolution             = "maintain-resolution"
	Balanced                       = "balanced"
	MaintainFramerateAndResolution = "maintain-framerate-and-resolution"
)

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
			StartBitrateKbps: 300,
			MaxBitrateKbps:   1_000_000,
			InitialRTT:       200 * time.Millisecond,
			FeedbackHistory:  60 * time.Second,
			Throughput: Throughput{
				WindowPackets:     20,
				MaxWindowPackets:  500,
				MinWindowDuration: time.Second,
				MaxWindowDuration: 5 * time.Second,
				RequiredPackets:   10,
			},
			InterArrival: InterArrival{
				SendTimeGroupLength:        5 * time.Millisecond,
				BurstDeltaThreshold:        5 * time.Millisecond,
				MaxBurstDuration:           100 * time.Millisecond,
				ArrivalTimeOffsetThreshold: 3 * time.Second,
				ReorderedResetThreshold:    3,
				StreamTimeout:              2 * time.Second,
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
				NearCapacityRatio:           0,
				NearCapacityPacketBytes:     1200,
				NearCapacityFrameRate:       30,
				ResponseTimeOffset:          100 * time.Millisecond,
				MinNearCapacityIncreaseKbps: 4,
				ThroughputLimitFactor:       1.5,
				ThroughputLimitOffsetKbps:   10,
				Beta:                        0.85,
				DecreaseOffsetKbps:          5,
				MinReductionInterval:        10 * time.Millisecond,
				MaxReductionInterval:        200 * time.Millisecond,
				CapacityDeviations:          3,
				CapacityMinDeviation:        0.4,
				CapacityMaxDeviation:        2.5,
				CapacitySampleWeight:        0.05,
				StaleCapacityAfter:          0,
				ApplicationLimitedRatio:     0,
				ApplicationLimitedWindow:    500 * time.Millisecond,
			},
			Loss: Loss{
				MinPackets:               20,
				IncreaseThresholdPercent: 2,
				DecreaseThresholdPercent: 10,
				DecreaseFactor:           0.5,
				DecreaseInterval:         300 * time.Millisecond,
			},
			LossBased: LossBased{
				Enabled:                                true,
				InstantUpperBoundBwBalanceKbps:         100,
				InstantUpperBoundLossOffset:            0.05,
				InherentLossUpperBoundBwBalanceKbps:    100,
				LossThresholdOfHighBandwidthPreference: 0.2,
				UseByteLossRate:                        true,
				ObservationDurationLowerBound:          250 * time.Millisecond,
				ObservationWindowSize:                  15,
				MinNumObservations:                     3,
				BwRampupUpperBoundFactor:               1.5,
				BwRampupUpperBoundInHoldFactor:         1.2,
				BwRampupUpperBoundHoldThreshold:        1.3,
				BoundBestCandidate:                     true,
				UseInStartPhase:                        true,
				LowerBoundByAckedRateFactor:            1.0,
				HoldDurationFactor:                     2.0,
				PaddingDuration:                        2 * time.Second,
			},
			Probing: Probing{
				Enabled:                            true,
				FirstExponentialProbeScale:         3,
				SecondExponentialProbeScale:        6,
				FurtherExponentialProbeScale:       2,
				FurtherProbeThreshold:              0.7,
				ALRProbingInterval:                 5 * time.Second,
				ALRProbeScale:                      2,
				ProbeOnMaxAllocatedBitrateChange:   true,
				FirstAllocationProbeScale:          1,
				SecondAllocationProbeScale:         2,
				AllocationProbeLimitByCurrentScale: 2,
				MinProbePacketsSent:                5,
				MinProbeDuration:                   15 * time.Millisecond,
				MinProbeDelta:                      2 * time.Millisecond,
				LossLimitedProbeScale:              1.5,
				SkipProbeMaxAllocatedScale:         1,
				MaxProbingBitrateKbps:              5_000,
				MaxProbeDelay:                      10 * time.Millisecond,
				MinPacketSizeBytes:                 200,
			},
		},
		Pacing: Pacing{
			Factor:          1.1,
			BurstInterval:   40 * time.Millisecond,
			MaxBurstBytes:   63_000,
			MaxDebt:         500 * time.Millisecond,
			MaxQueueTime:    2 * time.Second,
			PaddingDuration: 5 * time.Millisecond,
		},
		Retransmission: Retransmission{
			MaxNacksPerPacket: 100,
			ResendRTTMargin:   5 * time.Millisecond,
		},
		Padding: Padding{
			Enabled:                true,
			PadUpToFactor:          1.2,
			MinPayloadPaddingBytes: 50,
			MaxPaddingSizeFactor:   3,
			PaddingPacketBytes:     255,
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
			KeyPictureInflation:    false,
			DegradationPreference:  MaintainFramerate,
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
			ReorderHold:        0,
			MaxPendingPictures: 256,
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
