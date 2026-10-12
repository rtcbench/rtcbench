"""
SVC (Scalable Video Coding) e2e tests.

Starts rtcbench with real SVC video and checks delivery, spatial adaptation,
and recovery through /health. Temporal layers stay enabled at every bitrate.

Add a new plugin by adding a tuple to the relevant SCENARIOS list and a test
function that takes the plugin's infra fixture.
"""
import time
from statistics import median

import pytest

from helpers import (
    JANUS_NETWORK,
    JITSI_NETWORK,
    LIVEKIT_NETWORK,
    MEDIASOUP_NETWORK,
    PLUGIN_ENV,
    apply_bandwidth_limit,
    rtcbench_run,
    poll_health_snapshot,
    poll_health_svc,
    record_svc_result,
    remove_bandwidth_limit,
)

# (config, min_active, timeout, min_sid, min_tid)
# min_sid=0: spatial layer depends on SFU forwarding decision.
# min_tid=2: all 3 temporal layers (0, 1, 2) should be observed.
LIVEKIT_SVC_SCENARIOS = [
    ("smoke.yml", 1, 180, 0, 2),
]
JITSI_SVC_SCENARIOS = [
    ("smoke.yml", 1, 180, 0, 2),
]
JANUS_SVC_SCENARIOS = [
    ("smoke.yml", 1, 180, 0, 2),
]
MEDIASOUP_SVC_SCENARIOS = [
    ("smoke.yml", 1, 180, 0, 2),
]


# ---------------------------------------------------------------------------
# Shared helpers
# ---------------------------------------------------------------------------


def _active_viewers(data: dict) -> list:
    return [v for v in data["viewers"] if v["last_seen_ago_ms"] <= 30_000]


def _avg_bitrate(data: dict) -> float:
    active = _active_viewers(data)
    if not active:
        return 0
    return sum(v["bitrate_1s_bps"] for v in active) / len(active)


def _max_sid(data: dict) -> int:
    active = _active_viewers(data)
    if not active:
        return -1
    return max(v["frame_sid"] for v in active)


def _max_tid(data: dict) -> int:
    active = _active_viewers(data)
    if not active:
        return -1
    return max(v.get("max_recv_tid", 0) for v in active)


def _run_svc_delivery(test_svc_video_dir, network, env, config, min_active, timeout, min_sid, min_tid, label):
    with rtcbench_run(
        config,
        test_svc_video_dir,
        network=network,
        env=env,
    ) as (url, _proc):
        try:
            result = poll_health_svc(
                url, timeout, min_active, min_sid=min_sid, min_tid=min_tid,
                min_bitrate_bps=50_000,
            )
        except TimeoutError as e:
            pytest.fail(str(e))

    record_svc_result(label, result)

    active = [v for v in result["viewers"] if v["last_seen_ago_ms"] <= 30_000]
    assert result["viewers_active"] >= min_active
    for v in active:
        assert v["frame_sid"] >= min_sid, (
            f"{v['nickname']}: frame_sid={v['frame_sid']} < {min_sid}"
        )
        assert v.get("max_recv_tid", 0) >= min_tid, (
            f"{v['nickname']}: max_recv_tid={v.get('max_recv_tid', 0)} < {min_tid}"
        )
        assert v["smooth_fps"] > 0, f"{v['nickname']}: fps is 0"


# (rate_kbit, description)
BANDWIDTH_STEPS = [
    (5000,  "5.0 Mbps - generous headroom"),
    (2500,  "2.5 Mbps - moderate constraint"),
    (1500,  "1.5 Mbps - significant constraint"),
    (800,   "0.8 Mbps - severe constraint"),
]


def _run_svc_bandwidth_degradation(test_svc_video_dir, network, env):
    """Require live layer reduction under congestion and recovery after it clears."""
    with rtcbench_run(
        "smoke.yml",
        test_svc_video_dir,
        network=network,
        env=env,
        cap_add=["NET_ADMIN"],
    ) as (url, proc):
        baseline = poll_health_svc(
            url, 60, 1, min_sid=2, min_tid=2, min_bitrate_bps=2_000_000,
        )
        min_active = baseline["viewers_active"]
        results = []
        try:
            for rate_kbit, desc in BANDWIDTH_STEPS:
                apply_bandwidth_limit(proc.container_name, rate_kbit)
                time.sleep(10)
                samples = []
                for _ in range(5):
                    time.sleep(1)
                    snap = poll_health_snapshot(url, 30)
                    assert snap is not None, f"no health data under {desc}"
                    active = _active_viewers(snap)
                    assert len(active) >= min_active, f"viewers disconnected under {desc}"
                    for viewer in active:
                        assert viewer["last_seen_ago_ms"] < 5_000, f"stale video under {desc}"
                    samples.append(snap)
                for nickname in {v["nickname"] for v in _active_viewers(samples[0])}:
                    received = [v for snap in samples for v in _active_viewers(snap)
                                if v["nickname"] == nickname]
                    assert len(received) == len(samples), f"{nickname} disappeared under {desc}"
                    assert median(v["fps_1s"] for v in received) > 0, f"video stopped under {desc}"
                    assert median(v["bitrate_1s_bps"] for v in received) > 50_000, f"video starved under {desc}"
                results.append(tuple(median(measure(snap) for snap in samples)
                                     for measure in (_avg_bitrate, _max_sid, _max_tid)))
                print(f"{desc}: bitrate={results[-1][0]/1e6:.2f} Mbps, "
                      f"S{results[-1][1]}T{results[-1][2]}")
        finally:
            remove_bandwidth_limit(proc.container_name)

        final_bps, final_sid, final_tid = results[-1]
        assert final_bps < _avg_bitrate(baseline) * 0.6
        assert final_sid < _max_sid(baseline), "spatial layers did not adapt"
        assert final_tid == 2, "temporal layers should remain enabled"
        assert final_bps < results[0][0], "bitrate did not decrease across constraints"
        recovery = poll_health_svc(
            url, 60, min_active, min_sid=2, min_tid=2,
            min_bitrate_bps=int(_avg_bitrate(baseline) * 0.8),
        )
        for viewer in _active_viewers(recovery):
            assert viewer["last_seen_ago_ms"] < 5_000
            assert viewer["fps_1s"] > 0
            assert viewer["bitrate_1s_bps"] >= _avg_bitrate(baseline) * 0.8


# ---------------------------------------------------------------------------
# LiveKit
# ---------------------------------------------------------------------------


def _svc_env(plugin, test_svc_video_dir) -> dict:
    """Senders use the fixture's lower-rate encodings (cameras.svc.ladder)."""
    env = dict(PLUGIN_ENV[plugin])
    if (test_svc_video_dir / "ladder").is_dir():
        env["SVC_LADDER"] = "/test-videos/ladder"
    return env


@pytest.mark.xdist_group("livekit")
@pytest.mark.parametrize(
    "config,min_active,timeout,min_sid,min_tid",
    LIVEKIT_SVC_SCENARIOS,
    ids=[f"livekit-svc-{s[0].removesuffix('.yml')}" for s in LIVEKIT_SVC_SCENARIOS],
)
def test_livekit_svc_delivery(
    livekit_infra, test_svc_video_dir, config, min_active, timeout, min_sid, min_tid
):
    _run_svc_delivery(
        test_svc_video_dir, LIVEKIT_NETWORK, _svc_env("livekit", test_svc_video_dir),
        config, min_active, timeout, min_sid, min_tid,
        f"livekit-svc-{config.removesuffix('.yml')}",
    )


@pytest.mark.xdist_group("livekit")
def test_livekit_svc_bandwidth_degradation(livekit_infra, test_svc_video_dir):
    _run_svc_bandwidth_degradation(test_svc_video_dir, LIVEKIT_NETWORK, _svc_env("livekit", test_svc_video_dir))


# ---------------------------------------------------------------------------
# Jitsi
# ---------------------------------------------------------------------------


@pytest.mark.xdist_group("jitsi")
@pytest.mark.parametrize(
    "config,min_active,timeout,min_sid,min_tid",
    JITSI_SVC_SCENARIOS,
    ids=[f"jitsi-svc-{s[0].removesuffix('.yml')}" for s in JITSI_SVC_SCENARIOS],
)
def test_jitsi_svc_delivery(
    jitsi_infra, test_svc_video_dir, config, min_active, timeout, min_sid, min_tid
):
    _run_svc_delivery(
        test_svc_video_dir, JITSI_NETWORK, _svc_env("jitsi", test_svc_video_dir),
        config, min_active, timeout, min_sid, min_tid,
        f"jitsi-svc-{config.removesuffix('.yml')}",
    )


@pytest.mark.xdist_group("jitsi")
def test_jitsi_svc_bandwidth_degradation(jitsi_infra, test_svc_video_dir):
    _run_svc_bandwidth_degradation(test_svc_video_dir, JITSI_NETWORK, _svc_env("jitsi", test_svc_video_dir))


# ---------------------------------------------------------------------------
# Janus
# ---------------------------------------------------------------------------


@pytest.mark.xdist_group("janus")
@pytest.mark.parametrize(
    "config,min_active,timeout,min_sid,min_tid",
    JANUS_SVC_SCENARIOS,
    ids=[f"janus-svc-{s[0].removesuffix('.yml')}" for s in JANUS_SVC_SCENARIOS],
)
def test_janus_svc_delivery(
    janus_infra, test_svc_video_dir, config, min_active, timeout, min_sid, min_tid
):
    _run_svc_delivery(
        test_svc_video_dir, JANUS_NETWORK, _svc_env("janus", test_svc_video_dir),
        config, min_active, timeout, min_sid, min_tid,
        f"janus-svc-{config.removesuffix('.yml')}",
    )


@pytest.mark.xdist_group("janus")
def test_janus_svc_bandwidth_degradation(janus_infra, test_svc_video_dir):
    _run_svc_bandwidth_degradation(test_svc_video_dir, JANUS_NETWORK, _svc_env("janus", test_svc_video_dir))


# ---------------------------------------------------------------------------
# Mediasoup
# ---------------------------------------------------------------------------


@pytest.mark.xdist_group("mediasoup")
@pytest.mark.parametrize(
    "config,min_active,timeout,min_sid,min_tid",
    MEDIASOUP_SVC_SCENARIOS,
    ids=[f"mediasoup-svc-{s[0].removesuffix('.yml')}" for s in MEDIASOUP_SVC_SCENARIOS],
)
def test_mediasoup_svc_delivery(
    mediasoup_infra, test_svc_video_dir, config, min_active, timeout, min_sid, min_tid
):
    _run_svc_delivery(
        test_svc_video_dir, MEDIASOUP_NETWORK, _svc_env("mediasoup", test_svc_video_dir),
        config, min_active, timeout, min_sid, min_tid,
        f"mediasoup-svc-{config.removesuffix('.yml')}",
    )


@pytest.mark.xdist_group("mediasoup")
def test_mediasoup_svc_bandwidth_degradation(mediasoup_infra, test_svc_video_dir):
    _run_svc_bandwidth_degradation(test_svc_video_dir, MEDIASOUP_NETWORK, _svc_env("mediasoup", test_svc_video_dir))
