"""
Video delivery e2e tests.

Each scenario starts rtcbench against a live SFU stack, polls the /health
endpoint until all expected viewers are active with healthy bitrate and fps,
then asserts on the result.

Adding a new scenario: add one tuple to the relevant SCENARIOS list.
No Makefile changes needed — pytest discovers and names the test automatically.
"""
import pytest
import yaml

from helpers import (
    JANUS_NETWORK, JITSI_NETWORK, LIVEKIT_NETWORK, MEDIASOUP_NETWORK,
    PLUGIN_ENV, REPO_ROOT, rtcbench_run, poll_health, record_result,
)

JANUS_SCENARIOS = [
    ("smoke.yml",      1, 120),
    ("smoke-1s3v.yml", 3, 120),
    ("smoke-2s3v.yml", 6, 120),
    ("smoke-2s2v-serial.yml", 2, 90),
]

JITSI_SCENARIOS = [
    ("smoke.yml",      1, 300),
    ("smoke-1s3v.yml", 3, 300),
    ("smoke-2s3v.yml", 6, 300),
    ("smoke-2s2v-serial.yml", 2, 90),
]

LIVEKIT_SCENARIOS = [
    ("smoke.yml",      1, 120),
    ("smoke-1s3v.yml", 3, 120),
    ("smoke-2s3v.yml", 6, 300),
    ("smoke-2s2v-serial.yml", 2, 90),
]

MEDIASOUP_SCENARIOS = [
    ("smoke.yml",      1, 120),
    ("smoke-1s3v.yml", 3, 120),
    ("smoke-2s3v.yml", 6, 120),
    ("smoke-2s2v-serial.yml", 2, 90),
]


@pytest.mark.xdist_group("janus")
@pytest.mark.parametrize(
    "config,min_active,timeout",
    JANUS_SCENARIOS,
    ids=[f"janus-{s[0].removesuffix('.yml')}" for s in JANUS_SCENARIOS],
)
def test_janus_delivery(janus_infra, test_video_dir, config, min_active, timeout):
    with rtcbench_run(config, test_video_dir, network=JANUS_NETWORK, env=PLUGIN_ENV["janus"]) as (url, _proc):
        try:
            result = poll_health(url, timeout, min_active)
        except TimeoutError as e:
            pytest.fail(str(e))

    record_result(f"janus-{config.removesuffix('.yml')}", result)

    active = [v for v in result["viewers"] if v["last_seen_ago_ms"] <= 30_000]
    assert result["viewers_active"] >= min_active
    for v in active:
        assert v["smooth_bitrate_bps"] >= 3_000_000, (
            f"{v['nickname']}: bitrate {v['smooth_bitrate_bps']/1000:.0f}kbps < 3000kbps"
        )
        assert v["smooth_fps"] > 0, f"{v['nickname']}: fps is 0"


@pytest.mark.xdist_group("jitsi")
@pytest.mark.parametrize(
    "config,min_active,timeout",
    JITSI_SCENARIOS,
    ids=[f"jitsi-{s[0].removesuffix('.yml')}" for s in JITSI_SCENARIOS],
)
def test_jitsi_delivery(jitsi_infra, test_video_dir, config, min_active, timeout):
    with rtcbench_run(config, test_video_dir, network=JITSI_NETWORK, env=PLUGIN_ENV["jitsi"]) as (url, _proc):
        try:
            result = poll_health(url, timeout, min_active)
        except TimeoutError as e:
            pytest.fail(str(e))

    record_result(f"jitsi-{config.removesuffix('.yml')}", result)

    active = [v for v in result["viewers"] if v["last_seen_ago_ms"] <= 30_000]
    assert result["viewers_active"] >= min_active
    for v in active:
        assert v["smooth_bitrate_bps"] >= 3_000_000, (
            f"{v['nickname']}: bitrate {v['smooth_bitrate_bps']/1000:.0f}kbps < 3000kbps"
        )
        assert v["smooth_fps"] > 0, f"{v['nickname']}: fps is 0"


@pytest.mark.xdist_group("livekit")
@pytest.mark.parametrize(
    "config,min_active,timeout",
    LIVEKIT_SCENARIOS,
    ids=[f"livekit-{s[0].removesuffix('.yml')}" for s in LIVEKIT_SCENARIOS],
)
def test_livekit_delivery(livekit_infra, test_video_dir, config, min_active, timeout):
    with rtcbench_run(config, test_video_dir, network=LIVEKIT_NETWORK, env=PLUGIN_ENV["livekit"]) as (url, _proc):
        try:
            result = poll_health(url, timeout, min_active)
        except TimeoutError as e:
            pytest.fail(str(e))

    record_result(f"livekit-{config.removesuffix('.yml')}", result)

    active = [v for v in result["viewers"] if v["last_seen_ago_ms"] <= 30_000]
    assert result["viewers_active"] >= min_active
    for v in active:
        assert v["smooth_bitrate_bps"] >= 3_000_000, (
            f"{v['nickname']}: bitrate {v['smooth_bitrate_bps']/1000:.0f}kbps < 3000kbps"
        )
        assert v["smooth_fps"] > 0, f"{v['nickname']}: fps is 0"


@pytest.mark.parametrize("plugin,network", [
    pytest.param("janus", JANUS_NETWORK, marks=pytest.mark.xdist_group("janus")),
    pytest.param("jitsi", JITSI_NETWORK, marks=pytest.mark.xdist_group("jitsi")),
    pytest.param("livekit", LIVEKIT_NETWORK, marks=pytest.mark.xdist_group("livekit")),
    pytest.param("mediasoup", MEDIASOUP_NETWORK, marks=pytest.mark.xdist_group("mediasoup")),
])
@pytest.mark.parametrize("participants,video_fixture,min_bitrate", [
    (3, "test_video_dir", 3_000_000),
    (10, "test_video_dir_1mbps", 800_000),
])
def test_mixed_role(request, tmp_path, plugin, network, participants, video_fixture, min_bitrate):
    request.getfixturevalue(f"{plugin}_infra")
    video_dir = request.getfixturevalue(video_fixture)
    config = yaml.safe_load((REPO_ROOT / "ci/smoke-3both.yml").read_text())
    config["spec"]["conference"]["name"] = f"room-{1234 + participants}"
    config["spec"]["conference"]["usersPerRoom"] = participants
    config["spec"]["conference"]["cameras"]["perRoom"] = participants
    path = tmp_path / "mixed.yml"
    path.write_text(yaml.safe_dump(config))
    streams = participants * (participants - 1)
    with rtcbench_run(path, video_dir, network=network, env=PLUGIN_ENV[plugin]) as (url, _proc):
        result = poll_health(url, 180, min_active=streams, min_bitrate_bps=min_bitrate)

    record_result(f"{plugin}-mixed-{participants}both", result)
    active = [v for v in result["viewers"] if v["last_seen_ago_ms"] <= 30_000]
    assert len(active) == streams
    receivers = {}
    for v in active:
        participant = v["nickname"].rsplit("[", 1)[0]
        receivers[participant] = receivers.get(participant, 0) + 1
        assert v["smooth_bitrate_bps"] >= min_bitrate
        assert v["smooth_fps"] > 0
    assert sorted(receivers.values()) == [participants - 1] * participants


@pytest.mark.xdist_group("mediasoup")
@pytest.mark.parametrize(
    "config,min_active,timeout",
    MEDIASOUP_SCENARIOS,
    ids=[f"mediasoup-{s[0].removesuffix('.yml')}" for s in MEDIASOUP_SCENARIOS],
)
def test_mediasoup_delivery(mediasoup_infra, test_video_dir, config, min_active, timeout):
    with rtcbench_run(config, test_video_dir, network=MEDIASOUP_NETWORK, env=PLUGIN_ENV["mediasoup"]) as (url, _proc):
        try:
            result = poll_health(url, timeout, min_active)
        except TimeoutError as e:
            pytest.fail(str(e))

    record_result(f"mediasoup-{config.removesuffix('.yml')}", result)

    active = [v for v in result["viewers"] if v["last_seen_ago_ms"] <= 30_000]
    assert result["viewers_active"] >= min_active
    for v in active:
        assert v["smooth_bitrate_bps"] >= 3_000_000, (
            f"{v['nickname']}: bitrate {v['smooth_bitrate_bps']/1000:.0f}kbps < 3000kbps"
        )
        assert v["smooth_fps"] > 0, f"{v['nickname']}: fps is 0"
