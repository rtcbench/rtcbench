# WebRTC tuning

`spec.webrtc` sets the numbers behind the participants' WebRTC behaviour: bandwidth estimation, pacing, padding, retransmission, key frames, SVC layers, the encoder model and the receiver's timers. Every key is optional. A key you leave out keeps its default, and the defaults are the values rtcbench uses to behave like Chromium, so a config without `spec.webrtc` behaves as it did before the section existed.

[`config-examples/webrtc-tuning.yml`](../config-examples/webrtc-tuning.yml) lists every key at its default. Copy the keys you want to change:

```yaml
spec:
  webrtc:
    pacing:
      factor: 2.5
    padding:
      enabled: false
    receiver:
      keyframeRequest:
        stallWait: 1s
```

Durations are strings such as `40ms` or `3s`. A misspelled key fails the config with its name, and an out-of-range value fails it with the key's full name, so a typo is never silently ignored.

Wire formats are not tunable: the VP9 payload descriptor, the dependency descriptor structure and the jitter arithmetic follow their specifications and Chromium's code.

"rtcbench" in the last column marks a rule of rtcbench's own, not a Chromium value.

## Where each group applies

| Group | Applies to |
| --- | --- |
| `bandwidthEstimation`, `pacing`, `padding`, `retransmission.resendRTTMargin` | SVC publishers, on every SFU |
| `retransmission.maxNacksPerPacket` | Janus, Jitsi and mediasoup connections; LiveKit connections use the LiveKit SDK's NACK policy |
| `keyframes` | every publisher |
| `layers.hysteresis` | SVC publishers without `cameras.svc.ladder` |
| `layers.spatialRateScaling` | SVC publishers whose layer rates could not be measured from the recording, including the layer bitrates they declare to LiveKit |
| `layers.dependencyDescriptor` | LiveKit publishers with 3 spatial x 3 temporal layers |
| `encoder` | SVC publishers with `cameras.svc.ladder`; `encoder.qualityScaler` and `encoder.frameDropper` only when the ladder has a 720p family |
| `receiver` | every viewer |

## bandwidthEstimation

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `startBitrateKbps` | `0` | start of the estimate; 0 starts at the recording's measured bitrate | rtcbench |
| `minBitrateKbps` | `100` | lowest estimate | rtcbench |
| `maxBitrateKbps` | `0` | highest estimate; 0 means 1.5 x the recording's bitrate + 10 kbps | rtcbench |
| `initialRTT` | `200ms` | round-trip time used until one is measured | `AimdRateControl` default RTT |
| `feedbackHistory` | `10s` | how long sent packets wait for transport feedback | rtcbench |
| `throughputWindow` | `500ms` | window for the acknowledged and sent rates | rtcbench |

### bandwidthEstimation.interArrival

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `sendTimeGroupLength` | `5ms` | send-time span of one packet group | `InterArrivalDelta` send time group length |
| `burstDeltaThreshold` | `5ms` | arrival gap within which a packet joins the group as a burst | burst delta threshold |
| `maxBurstDuration` | `100ms` | longest burst | max burst duration |
| `arrivalTimeOffsetThreshold` | `3s` | arrival deltas at or above this are dropped | arrival time offset threshold |

### bandwidthEstimation.trendline

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `windowSize` | `20` | points in the delay regression | `TrendlineEstimator` window size |
| `smoothingCoefficient` | `0.9` | smoothing of the accumulated delay | smoothing coefficient |
| `thresholdGain` | `4` | gain on the trend before comparing it with the threshold | threshold gain |
| `minNumDeltas` | `60` | sample count the gain is scaled by, at most | min number of deltas |
| `overusingTimeThreshold` | `10ms` | time above the threshold before overuse | overusing time threshold |
| `initialThresholdMs` | `12.5` | starting threshold | initial threshold |
| `thresholdUpGain` | `0.0087` | adaptation rate when the trend is above the threshold | k up |
| `thresholdDownGain` | `0.039` | adaptation rate when it is below | k down |
| `maxAdaptOffsetMs` | `15` | no adaptation when the trend exceeds the threshold by more | max adapt offset |
| `minThresholdMs` | `6` | lowest threshold | threshold clamp |
| `maxThresholdMs` | `600` | highest threshold | threshold clamp |

### bandwidthEstimation.aimd

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `increasePerSecond` | `1.08` | growth factor per second away from the link capacity | `AimdRateControl` multiplicative increase |
| `minIncreaseKbps` | `1` | smallest multiplicative step | multiplicative increase minimum |
| `nearCapacityRatio` | `0.8` | growth turns additive above this share of the link capacity; 0 makes it additive whenever a capacity is known | rtcbench |
| `nearCapacityPacketBytes` | `1200` | packet size in the additive step | near-max increase packet size |
| `nearCapacityFrameRate` | `30` | frame rate in the additive step | near-max increase frame rate |
| `responseTimeOffset` | `100ms` | additive response time is 2 x (RTT + this) | response time |
| `minNearCapacityIncreaseKbps` | `4` | smallest additive increase per second | minimum increase rate |
| `throughputLimitFactor` | `1.5` | increases stop at this x acknowledged throughput | increase limit |
| `throughputLimitOffsetKbps` | `10` | plus this | increase limit |
| `beta` | `0.85` | decrease to this x acknowledged throughput on overuse | beta |
| `minDecreaseInterval` | `200ms` | next decrease waits at least this, or one RTT if longer | rtcbench |
| `capacityDeviations` | `3` | the link capacity is forgotten once throughput exceeds it by this many deviations | `LinkCapacityEstimator` upper bound |
| `capacityMinDeviation` | `0.4` | deviation used for that bound | deviation floor |
| `staleCapacityAfter` | `5s` | also forget it after this long of normal delivery; 0 turns this off | rtcbench |
| `applicationLimitedRatio` | `0.7` | hold the estimate when less than this share of it is being sent | rtcbench |

### bandwidthEstimation.loss

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `window` | `500ms` | loss measurement window | rtcbench |
| `decreaseThresholdPercent` | `10` | loss above this cuts the estimate | classic loss-based branch |
| `decreaseFactor` | `0.5` | cut is this x the loss fraction | classic loss-based branch |

## pacing

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `factor` | `1.1` | pacing rate as a multiple of the estimate | pacing multiplier for video with transport-wide feedback |
| `burstInterval` | `40ms` | how much pacing time may leave at once | `PacingController` burst interval |
| `maxBurstBytes` | `63000` | largest burst | max burst size |
| `maxDebt` | `500ms` | pacing and padding debt cap | max debt in time |
| `maxQueueTime` | `2s` | the rate rises so a queued picture leaves within this | max expected queue length |

## retransmission

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `maxNacksPerPacket` | `10` | NACKs sent for one missing packet | `NackRequester` max retries |
| `resendRTTMargin` | `5ms` | a packet is not resent again within RTT + this | `RTPSender` NACK handling |

## padding

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `enabled` | `true` | send RTX padding while a spatial layer is off | |
| `padUpToFactor` | `1.2` | pad up to this x the rate that enables every layer | `CalculateMaxPadBitrateBps` |
| `minPayloadPaddingBytes` | `50` | send RTX copies of a recent packet while at least this much padding is wanted | `RTPSender::GeneratePadding` |
| `maxPaddingSizeFactor` | `3` | a copy may overshoot the request up to this x | `GeneratePadding` overshoot limit |
| `paddingPacketBytes` | `224` | size of a padding-only packet, at most 255 | max padding length |

## keyframes

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `minInterval` | `300ms` | a PLI or FIR is served at most once per this | minimum key frame send interval |

## layers

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `hysteresis` | `1.2` | a layer turns on at this x its start rate | `SvcRateAllocator` hysteresis |
| `spatialRateScaling` | `0.55` | split of the total between spatial layers | spatial layering rate scaling factor |
| `dependencyDescriptor` | `true` | offer and send the dependency descriptor | `RtpSenderVideo` |

## encoder

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `packetOverheadBytes` | `58` | per-packet overhead taken off the encoder target | `RtpVideoSender` overhead (the size is rtcbench's) |
| `maxRetransmissionShare` | `0.5` | largest share of the target set aside for retransmissions | `FecControllerDefault` |
| `overshootWindow` | `3s` | window of the encoder overshoot factor | `EncoderBitrateAdjuster` window |
| `layoutChangeFrames` | `30` | pictures after a layer change that use the fixed factor below | min frames since layout change |
| `layoutChangeFactor` | `1.2` | overshoot factor for those pictures | default utilization factor |

### encoder.frameDropper

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `initialBuffer` | `500ms` | starting buffer level | libvpx initial buffer |
| `optimalBuffer` | `600ms` | optimal buffer level | libvpx optimal buffer |
| `maxBuffer` | `1s` | buffer size | libvpx buffer size |
| `dropThresholdPercent` | `30` | drops start below this share of the optimal level | libvpx drop frame threshold |

### encoder.qualityScaler

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `lowQP` | `149` | scale up at or below this average quantizer | VP9 low QP threshold |
| `highQP` | `205` | scale down above this | VP9 high QP threshold |
| `checkPeriod` | `2s` | time between checks | `QualityScaler` measure interval |
| `slowerCheckFactor` | `2.5` | checks slow by this after scaling down | sample period scale factor |
| `minFrames` | `60` | frames needed before a decision | min frames needed to scale |
| `dropPercent` | `60` | scale down when this share of pictures would be dropped | frame drop percent threshold |
| `fastAlpha` | `0.9995` | per-millisecond decay of the fast quantizer average | fast filter |
| `slowAlpha` | `0.9999` | per-millisecond decay of the slow one | slow filter |

## receiver

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `keyframeRequest.startupWait` | `200ms` | ask for a key frame when nothing is decodable this long after the first packet | max wait for key frame |
| `keyframeRequest.stallWait` | `3s` | ask again after this long without a decodable picture | max wait for frame |
| `keyframeRequest.retryInterval` | `200ms` | time between repeated requests | key frame request period |
| `keyframeRequest.inactivityTimeout` | `5s` | stop asking after this long without any RTP | inactive duration |
| `reorderHold` | `200ms` | how long an incomplete picture waits for late packets | rtcbench |
| `maxPendingPictures` | `32` | pictures held at once | rtcbench |
| `timerInterval` | `200ms` | how often the receiver's timers run without packets | rtcbench |
