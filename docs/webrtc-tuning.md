# WebRTC tuning

`spec.webrtc` sets the numbers behind the participants' WebRTC behaviour: bandwidth estimation, pacing, padding, retransmission, key frames, SVC layers, the encoder model and the receiver's timers. Every key is optional, and a key you leave out keeps its default. The defaults are Chromium 149's values, checked against Chromium 149.0.7827.53's source (libwebrtc `5a7e0ff5`, the revision its DEPS pins), except the rows marked rtcbench, which are rtcbench's own rules; where a value of such a key reproduces Chromium's behaviour, its row says so.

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

Wire formats are not tunable. They follow their specifications and Chromium 149's code for camera VP9 L3T3: the VP9 payload descriptor in flexible mode with P_DIFF 4, 2 and 1, U on every frame and Z on the top configured spatial layer, a picture ID that starts at a random 15-bit value; the dependency descriptor with the full-SVC templates, chains and decode target indications, frame numbers from 1, and a structure that carries all three layers' resolutions and whose id advances when it changes. Each layer frame is split into packets of about equal size so that the whole RTP packet, header extensions included, stays within 1200 bytes less 2 bytes kept for RTX. Receive-side jitter follows Chromium's receive statistician and is exported in whole milliseconds rounded down, as getStats reports it.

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
| `encoder` | SVC publishers: `packetOverheadBytes` and `maxRetransmissionShare` set the encoder target that decides the layer count for every SVC publisher; the other keys need `cameras.svc.ladder`; `degradationPreference`, `encoder.qualityScaler` and `encoder.frameDropper` act only when the ladder has a 720p family |
| `receiver` | every viewer |

## bandwidthEstimation

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `startBitrateKbps` | `300` | start of the estimate; with `probing.enabled` the publisher probes at 3 x and 6 x this at once; 0 starts at the recording's measured bitrate | `PeerConnectionFactory` default start bitrate (an SDP x-google-start-bitrate would replace it); 0 is rtcbench's |
| `minBitrateKbps` | `0` | lowest estimate; the estimate also stays above 5 kbps and the minimum of the VP9 base layer the publisher sends, max(30, (600 x sqrt(width x height) - 95000) / 1000) kbps | `kCongestionControllerMinBitrate` raised to the encoder's minimum (`WebRTC-Bwe-MinAllocAsLowerBound`, base layer `minBitrate`): 121 kbps for a 480x270 base layer, 49 kbps for 320x180 |
| `maxBitrateKbps` | `1000000` | highest estimate; 0 means 1.5 x the recording's bitrate + 10 kbps | `SendSideBandwidthEstimation` `kDefaultMaxBitrate` (1 Gbps), used when the SDP sets no maximum; 0 is rtcbench's content bound |
| `initialRTT` | `200ms` | round-trip time the rate controller uses until a receiver report measures one | `AimdRateControl` `kDefaultRtt` |
| `feedbackHistory` | `60s` | how long sent packets wait for transport feedback | `TransportFeedbackAdapter` `kSendTimeHistoryWindow` |

### bandwidthEstimation.throughput

The acknowledged rate is the lower of the window's send and receive rates, with the largest gap between receive times replaced by the second largest (RobustThroughputEstimator).

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `windowPackets` | `20` | the acknowledged-rate window keeps more than this many packets | `RobustThroughputEstimatorSettings` `window_packets` |
| `maxWindowPackets` | `500` | and at most this many | `max_window_packets` |
| `minWindowDuration` | `1s` | and more than this span of receive time | `min_window_duration` |
| `maxWindowDuration` | `5s` | and at most this span | `max_window_duration` |
| `requiredPackets` | `10` | packets needed before there is an acknowledged rate | `required_packets` |

### bandwidthEstimation.interArrival

Send times are whole milliseconds and receive times are rounded down to 1 ms, and each feedback is grouped in receive-time order, as TransportFeedbackAdapter and DelayBasedBwe do.

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `sendTimeGroupLength` | `5ms` | a packet sent more than this after its group's first packet starts a new group, unless it belongs to a burst | `kSendTimeGroupLength` (`delay_based_bwe.cc`), passed to `InterArrivalDelta` |
| `burstDeltaThreshold` | `5ms` | a packet sent in the same millisecond as the group's last, or arriving at most this after the group's last packet and sooner than its send gap within `maxBurstDuration`, stays in the group | `kBurstDeltaThreshold` (`inter_arrival_delta.cc`) |
| `maxBurstDuration` | `100ms` | a burst ends once the group's arrivals span this long | `kMaxBurstDuration` (`inter_arrival_delta.cc`) |
| `arrivalTimeOffsetThreshold` | `3s` | grouping restarts when a group's arrival delta exceeds its feedback-time delta by this much | `InterArrivalDelta::kArrivalTimeOffsetThreshold` |
| `reorderedResetThreshold` | `3` | grouping restarts after this many groups in a row arrive out of order | `InterArrivalDelta::kReorderedResetThreshold` |
| `streamTimeout` | `2s` | the delay detector (grouping and trendline) restarts when feedback with received packets stops for longer than this | `kStreamTimeOut` (`delay_based_bwe.cc`) |

### bandwidthEstimation.trendline

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `windowSize` | `20` | points in the delay regression | `TrendlineEstimator` window size |
| `smoothingCoefficient` | `0.9` | smoothing of the accumulated delay | smoothing coefficient |
| `thresholdGain` | `4` | gain on the trend before comparing it with the threshold | threshold gain |
| `minNumDeltas` | `60` | sample count the gain is scaled by, at most | min number of deltas |
| `overusingTimeThreshold` | `10ms` | send time spent above the threshold (sum of group send-time gaps, the first counting half) before overuse | `kOverUsingTimeThreshold` |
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
| `nearCapacityRatio` | `0` | growth turns additive above this share of the link capacity; 0 makes it additive whenever a capacity is known | `AimdRateControl` grows additively whenever a link capacity is known (0); other values are rtcbench's |
| `nearCapacityPacketBytes` | `1200` | packet size in the additive step | near-max increase packet size |
| `nearCapacityFrameRate` | `30` | frame rate in the additive step | near-max increase frame rate |
| `responseTimeOffset` | `100ms` | additive response time is 2 x (RTT + this) | response time |
| `minNearCapacityIncreaseKbps` | `4` | smallest additive increase per second | minimum increase rate |
| `throughputLimitFactor` | `1.5` | increases stop at this x acknowledged throughput | increase limit |
| `throughputLimitOffsetKbps` | `10` | plus this | increase limit |
| `beta` | `0.85` | on overuse, decrease to this x acknowledged throughput less `decreaseOffsetKbps`, or to this x the link capacity when that cut would be above the estimate | `AimdRateControl` `kDefaultBackoffFactor` |
| `decreaseOffsetKbps` | `5` | taken off each overuse cut that is above it | `AimdRateControl` decrease |
| `minReductionInterval` | `10ms` | lower clamp of the RTT that must pass since the last rate change before another overuse cut | `AimdRateControl::TimeToReduceFurther` |
| `maxReductionInterval` | `200ms` | upper clamp of that RTT; a cut also comes at once when throughput is below half the estimate | `AimdRateControl::TimeToReduceFurther` |
| `capacityDeviations` | `3` | the link capacity is forgotten once throughput is this many deviations above it while increasing, or below it on a cut | `LinkCapacityEstimator` upper and lower bounds |
| `capacityMinDeviation` | `0.4` | lowest normalised deviation of the link capacity, and its starting value | `LinkCapacityEstimator` deviation clamp |
| `capacityMaxDeviation` | `2.5` | highest normalised deviation | `LinkCapacityEstimator` deviation clamp |
| `capacitySampleWeight` | `0.05` | weight of each overuse throughput in the link capacity and deviation averages | `LinkCapacityEstimator::OnOveruseDetected` |
| `staleCapacityAfter` | `0s` | also forget it after this long of normal delivery; 0 turns this off | Chromium has no such reset (0); other values are rtcbench's |
| `applicationLimitedRatio` | `0` | no delay-based increase while less than this share of the target is being sent; 0 turns this off | Chromium 149 does not hold the delay-based estimate when application-limited (0); other values are rtcbench's |
| `applicationLimitedWindow` | `500ms` | window for the sent rate in that rule | rtcbench (acts only with `applicationLimitedRatio` above 0) |

### bandwidthEstimation.loss

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `minPackets` | `20` | packets a receiver-report loss fraction needs; reports are added up until then | `SendSideBandwidthEstimation` `kLimitNumPackets` |
| `increaseThresholdPercent` | `2` | receiver-report loss at or below this lets the estimate grow 8% per second, and higher loss up to `decreaseThresholdPercent` holds it; these receiver-report rules apply only until `lossBased` is ready (three transport-feedback observations, about 0.75 s), without transport-wide feedback, or with `lossBased.enabled: false` | classic loss-based branch `kDefaultLowLossThreshold`, which Chromium 149 skips once LossBasedBweV2 is ready |
| `decreaseThresholdPercent` | `10` | receiver-report loss above this cuts the estimate (same scope as `increaseThresholdPercent`) | classic loss-based branch `kDefaultHighLossThreshold` |
| `decreaseFactor` | `0.5` | the cut is the estimate x (1 - this x the loss fraction) | classic loss-based branch, (512 - fraction) / 512 |
| `decreaseInterval` | `300ms` | cuts are at least this plus the RTT apart, and one per loss fraction | `kBweDecreaseInterval` |

### bandwidthEstimation.lossBased

Chromium 149's LossBasedBweV2, which is on by default (the field-trial testing config's `WebRTC-Bwe-LossBasedBweV2` group repeats these defaults). Once it has `minNumObservations` observations of transport-wide feedback it replaces the receiver-report rules of `bandwidthEstimation.loss`. It fits a model of inherent loss plus loss from sending above a bandwidth to the recent observations, chooses among 1.02, 1 and 0.95 x the current estimate, the acknowledged rate (left out while application-limited and not padding) and the delay-based estimate, and keeps the result between `lowerBoundByAckedRateFactor` x the acknowledged rate and the lower of the delay-based estimate and `instantUpperBoundBwBalanceKbps` / (average loss - `instantUpperBoundLossOffset`). The cap is an upper bound, not where the estimate settles: in a closed-loop simulation of this algorithm under sustained random loss, the estimate decays toward the acknowledged rate from about 12% loss and reaches the minimum from 20%.

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `enabled` | `true` | use LossBasedBweV2; false keeps the receiver-report rules of `bandwidthEstimation.loss` for the whole call | `WebRTC-Bwe-LossBasedBweV2` `Enabled` |
| `instantUpperBoundBwBalanceKbps` | `100` | above `instantUpperBoundLossOffset` average loss the estimate is capped at this / (loss - offset): 2 Mbps at 10% loss, 1 Mbps at 15%, 667 kbps at 20% | `InstantUpperBoundBwBalance` |
| `instantUpperBoundLossOffset` | `0.05` | average loss up to which there is no cap | `InstantUpperBoundLossOffset` |
| `inherentLossUpperBoundBwBalanceKbps` | `100` | the model may put at most 0.05 + this / the candidate rate of the loss down to the link rather than to sending too fast | `InherentLossUpperBoundBwBalance` |
| `lossThresholdOfHighBandwidthPreference` | `0.2` | below this average loss the choice favours higher candidates, above it lower ones | `LossThresholdOfHighBandwidthPreference` |
| `useByteLossRate` | `true` | measure loss in bytes rather than packets | `UseByteLossRate` |
| `observationDurationLowerBound` | `250ms` | send-time span of one observation | `ObservationDurationLowerBound` |
| `observationWindowSize` | `15` | observations kept, weighted 0.9 per observation of age; the average loss leaves out the highest-loss and lowest-loss observations unless the highest-loss one was sent at twice the median rate or more | `ObservationWindowSize` |
| `minNumObservations` | `3` | observations before it replaces the receiver-report rules and, with `useInStartPhase`, ends the start phase that trusts the delay-based estimate and the REMB | `MinNumObservations` |
| `bwRampupUpperBoundFactor` | `1.5` | while loss-limited, an increase stops at this x the acknowledged rate | `BwRampupUpperBoundFactor` |
| `bwRampupUpperBoundInHoldFactor` | `1.2` | the same limit while the acknowledged rate is below `bwRampupUpperBoundHoldThreshold` x the last hold rate | `BwRampupUpperBoundInHoldFactor` |
| `bwRampupUpperBoundHoldThreshold` | `1.3` | see `bwRampupUpperBoundInHoldFactor` | `BwRampupUpperBoundHoldThreshold` |
| `boundBestCandidate` | `true` | when the bounds cut the chosen rate, keep the cut rate as the model's bandwidth and reset its inherent loss to 0 | `BoundBestCandidate` |
| `useInStartPhase` | `true` | end the start phase once ready | `UseInStartPhase` |
| `lowerBoundByAckedRateFactor` | `1` | the estimate stays at or above this x the acknowledged rate; 0 removes this floor | `LowerBoundByAckedRateFactor` |
| `holdDurationFactor` | `2` | after a loss-limited drop the estimate is held at the dropped rate (or the acknowledged rate if higher) for 300 ms, this many times longer after each further drop up to 60 s, until the delay-based estimate is the limit again; 0 turns the hold off | `HoldDurationFactor` |
| `paddingDuration` | `2s` | while it recovers from a loss-limited drop, pad up to the estimate for this long, or for as long as the estimate keeps rising, whatever `padding.enabled` says; 0 turns this padding off | `PaddingDuration`; the pacer pads up to the estimate in this state (`GoogCcNetworkController::GetPacingRates`) |

### bandwidthEstimation.probing

Probe clusters of padding (and of any media or retransmission that falls into them) that measure the path, as Chromium's `ProbeController`, `BitrateProber` and `ProbeBitrateEstimator` do. The defaults are libwebrtc's without field trials. Chromium 149's field-trial testing config, which Chromium applies unless it is a branded build or the config is turned off, sets `furtherExponentialProbeScale: 1.5`, `minProbeDelta: 20ms`, `skipIfEstimateLargerThanFractionOfMax: 0.9` and `alrProbeScale: 1.5` (`WebRTC-Bwe-ProbingConfiguration`); its other values need a network state estimate, which Chromium does not create.

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `enabled` | `true` | probe at the start, after each successful probe, after a large drop in or just after an application-limited period, and when the maximum allocated rate changes in one; false sends no probes | `ProbeController` (always on) |
| `firstExponentialProbeScale` | `3` | first start probe, this x the start bitrate | `p1` |
| `secondExponentialProbeScale` | `6` | second start probe, this x the start bitrate; 0 sends none | `p2` |
| `furtherExponentialProbeScale` | `2` | after a probe result above `furtherProbeThreshold` x the last probe rate, probe at this x the result | `step_size`; the testing config sets 1.5 |
| `furtherProbeThreshold` | `0.7` | share of the last probe rate a result must exceed to probe further | `further_probe_threshold` |
| `abortFurtherProbeIfMaxLowerThanCurrent` | `false` | stop probing further once the estimate is above the probing maximum or 2 x the maximum allocated rate | `abort_further` |
| `periodicAlrProbing` | `false` | probe every `alrProbingInterval` while application-limited | off for camera video: `RateControlSettings` `alr_probing` is false and no ALR experiment is set (`VideoSendStreamImpl`) |
| `alrProbingInterval` | `5s` | interval of those probes | `alr_interval` |
| `alrProbeScale` | `2` | those probes are at this x the estimate | `alr_scale`; the testing config sets 1.5 |
| `probeOnMaxAllocatedBitrateChange` | `true` | while application-limited, probe when the publisher's maximum allocated rate (the sum of its VP9 layers' maximum rates) changes | `probe_max_allocation` |
| `firstAllocationProbeScale` | `1` | first such probe at this x the new maximum allocated rate; 0 sends none | `alloc_p1` |
| `secondAllocationProbeScale` | `2` | second at this x it; 0 sends none | `alloc_p2` |
| `allocationProbeLimitByCurrentScale` | `2` | allocation probes stay at or below this x the estimate | `alloc_current_bwe_limit` |
| `minProbePacketsSent` | `5` | probes per cluster | `min_probe_packets_sent` |
| `minProbeDuration` | `15ms` | a cluster sends at least its rate x this | `min_probe_duration` |
| `minProbeDelta` | `2ms` | each probe sends at least the cluster rate x this, then waits until the cluster's bytes match its rate | `min_probe_delta`; the testing config sets 20ms |
| `lossLimitedProbeScale` | `1.5` | while `lossBased` is increasing from a loss-limited estimate, probes stay below this x the estimate; it sends none while decreasing or padding | `loss_limited_scale` |
| `skipIfEstimateLargerThanFractionOfMax` | `0` | skip a probe when the estimate is above this x the lower of the probing maximum and `skipProbeMaxAllocatedScale` x the maximum allocated rate; 0 never skips | `skip_if_est_larger_than_fraction_of_max`; the testing config sets 0.9 |
| `skipProbeMaxAllocatedScale` | `1` | scale of the maximum allocated rate in that rule | `skip_max_allocated_scale` |
| `maxProbingBitrateKbps` | `5000` | highest probe when `maxBitrateKbps` sets no maximum (1000000 or more); probes also stay at or below 2 x the maximum allocated rate | `kDefaultMaxProbingBitrate` |
| `maxProbeDelay` | `10ms` | a cluster whose next probe is later than this is dropped | `BitrateProberConfig` `max_probe_delay` |
| `minPacketSizeBytes` | `200` | a cluster starts with the first packet of at least this, or of the cluster's probe size if smaller | `BitrateProberConfig` `min_packet_size` |

## pacing

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `factor` | `1.1` | pacing rate as a multiple of the estimate | pacing multiplier for video with transport-wide feedback |
| `burstInterval` | `40ms` | how much pacing time may leave at once | `PacingController` burst interval |
| `maxBurstBytes` | `63000` | largest burst | max burst size |
| `maxDebt` | `500ms` | pacing and padding debt cap | max debt in time |
| `maxQueueTime` | `2s` | the rate rises so the queued pictures leave within this, from the queue's size and average wait | `PacingController::kMaxExpectedQueueLength` (queue time limit) |
| `paddingDuration` | `5ms` | padding is asked for this much of the padding rate at a time, once no picture is queued and the pacing and padding debts have drained | `PacingController::kTargetPaddingDuration` |

## retransmission

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `maxNacksPerPacket` | `100` | NACKs sent for one missing packet | `NackRequester` max retries (`kMaxNackRetries`); Chromium also NACKs at gap detection and resends once per RTT, where Pion resends on a fixed 100 ms tick |
| `resendRTTMargin` | `5ms` | a packet is not resent again within the measured RTT (0 until a receiver report) + this | `RTPSender::OnReceivedNack` (`SetRtt(5 + avg_rtt)`) and `RtpPacketHistory::VerifyRtt` |

## padding

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `enabled` | `true` | send RTX padding up to the pad-up-to rate, at most the target, whenever media alone sends less, with every spatial layer on too; probes and `lossBased` recovery padding are separate | `PacingController::PaddingToAdd` |
| `padUpToFactor` | `1.2` | pad up to this x the rate that enables every layer at the current resolution | `kVideoHysteresis` in `CalculateMaxPadBitrateBps`, recomputed when the quality scaler changes the resolution |
| `minPayloadPaddingBytes` | `50` | send RTX copies of a recent packet while at least this much padding is wanted | `RTPSender::GeneratePadding` |
| `maxPaddingSizeFactor` | `3` | a copy may overshoot the request up to this x | `GeneratePadding` overshoot limit |
| `paddingPacketBytes` | `255` | size of a padding-only packet, at most 255 | `kMaxPaddingLength` |

## keyframes

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `minInterval` | `300ms` | a PLI or FIR is served at most once per this; requests inside it are discarded | `EncoderRtcpFeedback` `kMinKeyframeSendIntervalMs` (rtcbench times a request from when its send loop sees it, at most a frame later) |

## layers

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `hysteresis` | `1.2` | without a ladder, a layer turns on at this x its start rate and off below 1 x, against the encoder target | rtcbench: Chromium 149's `SvcRateAllocator` has no hysteresis (set 1 for its rule); a fixed-rate recording cannot shrink to its target as Chromium's encoder does and needs the margin. 1.2 is Chromium's `kVideoHysteresis`, used only for the pad-up-to rate |
| `spatialRateScaling` | `0.55` | split of the total between spatial layers | spatial layering rate scaling factor |
| `dependencyDescriptor` | `true` | offer and send the dependency descriptor; `false` sends the VP9 payload descriptor alone, as Chromium does without the LiveKit web client | sending: `RTPSenderVideo::AddRtpHeaderExtensions` once negotiated; offering: the LiveKit web client turns it on for VP9 and AV1, Chromium 149 does not offer it on its own (`WebRTC-DependencyDescriptorAdvertised` is off) |

## encoder

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `packetOverheadBytes` | `58` | per-packet overhead taken off the encoder target, and charged by the pacer on top of each media payload | `RtpVideoSender::OnBitrateUpdated` per-packet overhead and `PacingController` packet size (RTP header and extensions plus IP, UDP and SRTP; the 58-byte size is rtcbench's). The packetization overhead of the last second is taken off too |
| `maxRetransmissionShare` | `0.5` | largest share of the target set aside for retransmissions | `FecControllerDefault` |
| `overshootWindow` | `3s` | window of each layer's overshoot factor | `EncoderBitrateAdjuster::kWindowSize` |
| `layoutChangeFrames` | `30` | layer frames after a spatial layer is added or removed, or the resolution changes, that use the fixed factor below | `EncoderBitrateAdjuster` `kMinFramesSinceLayoutChange` (10 pictures with three spatial layers) |
| `layoutChangeFactor` | `1.2` | overshoot factor for those frames and while a temporal layer has no sample | `EncoderBitrateAdjuster` `kDefaultUtilizationFactor` |
| `keyPictureInflation` | `false` | also divide the budget by how far served key frame requests inflated the recording over 3 s, at most 2 x | rtcbench; Chromium has no such divisor, its overshoot detector already counts the extra key frames |
| `degradationPreference` | `maintain-framerate` | `maintain-framerate`, `balanced`, `maintain-resolution` or `maintain-framerate-and-resolution`; the quality scaler runs only for the first two | `RTCRtpSendParameters.degradationPreference` (camera default `MAINTAIN_FRAMERATE`); `IsResolutionScalingEnabled` gates the `QualityScaler`. `balanced` changes only the resolution here |

### encoder.frameDropper

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `initialBuffer` | `500ms` | each layer's starting buffer level | `LibvpxVp9Encoder` `rc_buf_initial_sz` |
| `optimalBuffer` | `600ms` | each layer's optimal buffer level | `LibvpxVp9Encoder` `rc_buf_optimal_sz` |
| `maxBuffer` | `1s` | each layer's buffer size | `LibvpxVp9Encoder` `rc_buf_sz` |
| `dropThresholdPercent` | `30` | a picture counts as dropped while any active layer's buffer is at or below this share of its optimal level | `LibvpxVp9Encoder` `rc_dropframe_thresh` in libvpx's full-superframe mode: one picture encoded after two drops, never a key picture, plus libvpx's post-encode drop |

### encoder.qualityScaler

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `lowQP` | `149` | scale up at or below this average quantizer | VP9 low QP threshold |
| `highQP` | `205` | scale down above this | VP9 high QP threshold |
| `checkPeriod` | `2s` | time between checks | `QualityScaler` measure interval |
| `slowerCheckFactor` | `2.5` | checks slow by this after scaling down | sample period scale factor |
| `minFrames` | `60` | layer-frame samples needed before a decision | `QualityScaler` `kMinFramesNeededToScale` |
| `dropPercent` | `60` | scale down when this share of the drop-average samples are drops | `QualityScaler` `kFramedropPercentThreshold`; a dropped picture adds one sample per layer frame libvpx reports dropped (2 with three layers), an encoded one one per layer frame |
| `fastAlpha` | `0.9995` | per-millisecond decay of the fast quantizer average | fast filter |
| `slowAlpha` | `0.9999` | per-millisecond decay of the slow one | slow filter |

## receiver

| Key | Default | Controls | Chromium counterpart |
| --- | --- | --- | --- |
| `keyframeRequest.startupWait` | `200ms` | ask for a key frame when nothing is decodable this long after the first packet; a key-frame packet younger than this holds a request back | max wait for key frame (`kMaxWaitForKeyFrame`); Chromium's timer starts with the stream, so its first request falls 0 to 200 ms after the first packet |
| `keyframeRequest.stallWait` | `3s` | once a picture has decoded, ask again after this long without a decodable picture, and repeat at this period | max wait for frame (`kMaxWaitForFrame`), measured from the last frame released for decoding |
| `keyframeRequest.retryInterval` | `200ms` | time between repeated requests until the first picture decodes | max wait for key frame, which Chromium uses as the repeat period only while it needs a key frame |
| `keyframeRequest.inactivityTimeout` | `5s` | stop asking after this long without a media packet carrying payload | inactive duration (`kInactiveDuration`); padding, other payload types and RTX repairs do not count |
| `reorderHold` | `0s` | longest time a picture waits for missing packets, a missing picture or its references before it counts as lost; `0s` waits without a time limit | rtcbench; Chromium sets no time limit: a waiting picture is dropped when a newer one becomes decodable, for example a key frame |
| `maxPendingPictures` | `256` | pictures held at once; beyond this the oldest counts as lost | rtcbench memory bound; Chromium's limits are 800 frames and 2048 packets |
| `timerInterval` | `200ms` | how often the receiver's timers run without packets | rtcbench; Chromium's timers fire at their deadlines |
