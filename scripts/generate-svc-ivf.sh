#!/usr/bin/env bash
# Generate a VP9 SVC IVF file from a video source.
#
# Produces 3 spatial layers (270p / 540p / 1080p) × 3 temporal layers
# at 30 fps and ~3.5 Mbps aggregate by default.
#
# Prerequisites:
#   - ffmpeg (for MP4 → Y4M conversion)
#   - vp9_spatial_svc_encoder (libvpx's examples; VP9_SVC_ENCODER overrides its path)
#
# Usage:
#   ./generate-svc-ivf.sh [input.mp4] [output.ivf] [fps] [bitrate_kbps] [ladder_dir]
#
# With ladder_dir it also encodes the video at lower rates for cameras.svc.ladder, with the
# same flags and key pictures: each total split over 270p/540p/1080p as Chromium's
# SvcRateAllocator would (svc_rate_allocator.cc, svc_config.cc limits; WebRTC 5a7e0ff5),
# with two spatial layers below its 1425 kbps start rate for the third. The same video scaled to
# 1280x720 is encoded too (180p/360p/720p), the size Chromium's quality scaler falls back to
# when the encoder's quantizer runs high.
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
MP4="${1:-$DIR/../videos/1080p30.mp4}"
IVF="${2:-$DIR/../videos/svc-1080p30.ivf}"
FPS="${3:-30}"
BITRATE="${4:-3500}"
LADDER="${5:-}"
ENCODER="${VP9_SVC_ENCODER:-vp9_spatial_svc_encoder}"
JOBS="${SVC_ENCODER_JOBS:-4}"
[[ "$JOBS" =~ ^[1-9][0-9]*$ ]] || { echo "SVC_ENCODER_JOBS must be positive" >&2; exit 1; }
(( BITRATE >= 1425 )) || { echo "bitrate_kbps must reach the third layer's 1425 kbps start rate" >&2; exit 1; }
read -r L0 L1 L2 < <(awk -v total="$BITRATE" 'BEGIN {
    f = .55; d = 1 + f + f * f; t = total * 1000
    split("257000 879000 3367000", top)
    r[1] = f * f * t / d; r[2] = f * t / d; r[3] = t - r[1] - r[2]
    excess = 0
    for (i = 1; i <= 3; i++) {
        x = r[i] + excess; excess = 0
        if (x > top[i]) { excess = x - top[i]; x = top[i] }
        out[i] = int(x / 1000 + .5)
    }
    print out[1], out[2], out[3]
}')
temporal_rates() {
    awk -v r="$1" 'BEGIN { d = 1 + .55 + .55 * .55; printf "%d,%d,%d", int(r / d), int(r * (1 + .55 * .55) / d), r }'
}

if [ -f "$IVF" ] && { [ -z "$LADDER" ] || [ -f "$LADDER/.complete" ]; }; then
    echo "exists: $IVF ($(du -h "$IVF" | cut -f1))"
    exit 0
fi

for cmd in ffmpeg "$ENCODER"; do
    if ! command -v "$cmd" &>/dev/null; then
        echo "error: $cmd not found. Install it first." >&2
        exit 1
    fi
done

[ -f "$MP4" ] || { echo "error: $MP4 not found" >&2; exit 1; }

mkdir -p "$(dirname "$IVF")"

work="$(mktemp -d "$(dirname "$IVF")/.svc-XXXXXX")"
ladder_work=""
pids=()
cleanup() {
    for pid in "${pids[@]}"; do kill "$pid" 2>/dev/null || true; done
    for pid in "${pids[@]}"; do wait "$pid" 2>/dev/null || true; done
    rm -rf "$work"
    [ -z "$ladder_work" ] || rm -rf "$ladder_work"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
Y4M="$work/source.y4m"

echo "Converting $MP4 → Y4M..."
ffmpeg -i "$MP4" -an -vf scale=1920:1080 -r "$FPS" -pix_fmt yuv420p -f yuv4mpegpipe "$Y4M" -y -loglevel warning

if [ ! -f "$IVF" ]; then
    echo "Encoding VP9 SVC (3 spatial × 3 temporal layers, $BITRATE kbps, $FPS fps)..."
    # The example defaults to 3600 frames; allow it to reach the input's EOF.
    "$ENCODER" "$Y4M" -o "$work/recording.ivf" \
        --frames=4294967295 \
        --target-bitrate="$((L0 + L1 + L2))" \
        --min-q=2,2,2 --max-q=52,52,52 \
        --rc-end-usage=1 --lag-in-frames=0 --drop-frame=0 --aqmode=1 \
        --spatial-layers=3 --temporal-layers=3 --temporal-layering-mode=3 \
        --bitrates="$(temporal_rates "$L0"),$(temporal_rates "$L1"),$(temporal_rates "$L2")" \
        --scale-factors=1/4,1/2,1/1 --inter-layer-pred=0 \
        --kf-dist=32 --speed=8 --threads=2 \
        -w 1920 -h 1080 --timebase="1/$FPS"
    mv "$work/recording.ivf" "$IVF"
    echo "Created: $IVF ($(du -h "$IVF" | cut -f1))"
fi

[ -n "$LADDER" ] || exit 0
mkdir -p "$(dirname "$LADDER")"
ladder_work="$(mktemp -d "$(dirname "$LADDER")/.ladder-XXXXXX")"
mkdir "$ladder_work/output"
name="$(basename "$IVF" .ivf)"
pids=()
# encode_rows <y4m> <width> <height> <name suffix> reads rows of total_kbps and the spatial layer
# rates in kbps from stdin; temporal layers take 54.0/70.3/100 % of each.
encode_rows() {
    local y4m=$1 w=$2 h=$3 suffix=$4 total s0 s1 s2
    while read -r total s0 s1 s2; do
        # Steps are ~1.08x apart; leave out those within a step of the recording itself.
        (( total * 108 <= BITRATE * 100 )) || continue
        layers=3 scales=1/4,1/2,1/1 q=2,2,2 qmax=52,52,52 sum=$((s0 + s1))
        rates="$(temporal_rates "$s0"),$(temporal_rates "$s1")"
        if [ "$s2" = - ]; then
            layers=2 scales=1/4,1/2 q=2,2 qmax=52,52
        else
            rates="$rates,$(temporal_rates "$s2")"
            sum=$((sum + s2))
        fi
        # libvpx will not start when the layer rates add up to more than the target.
        "$ENCODER" "$y4m" -o "$ladder_work/output/$name$suffix-$total.ivf" \
            --frames=4294967295 \
            --target-bitrate="$sum" \
            --min-q="$q" --max-q="$qmax" \
            --rc-end-usage=1 --lag-in-frames=0 --drop-frame=0 --aqmode=1 \
            --spatial-layers="$layers" --temporal-layers=3 --temporal-layering-mode=3 \
            --bitrates="$rates" \
            --scale-factors="$scales" --inter-layer-pred=0 \
            --kf-dist=32 --speed=8 --threads=2 \
            -w "$w" -h "$h" --timebase="1/$FPS" > /dev/null &
        pids+=($!)
        if (( ${#pids[@]} >= JOBS )); then
            wait "${pids[0]}"
            pids=("${pids[@]:1}")
        fi
    done
}
encode_rows "$Y4M" 1920 1080 "" <<'RATES'
550 195 355 -
590 209 381 -
640 227 413 -
690 245 445 -
750 257 493 -
810 257 553 -
870 257 613 -
940 257 683 -
1020 257 763 -
1100 257 843 -
1430 234 425 772
1540 251 457 831
1670 257 512 901
1800 257 571 972
1950 257 640 1053
2100 257 709 1134
2270 257 788 1225
2450 257 870 1323
2650 257 879 1514
2860 257 879 1724
RATES
Y4M720="$work/source720.y4m"
ffmpeg -i "$Y4M" -vf scale=1280:720 -pix_fmt yuv420p -f yuv4mpegpipe "$Y4M720" -y -loglevel warning
encode_rows "$Y4M720" 1280 720 "-720p" <<'RATES'
300 106 194 -
330 117 213 -
360 128 232 -
400 142 258 -
430 142 288 -
470 142 328 -
510 142 368 -
560 142 418 -
900 142 272 486
970 142 304 524
1050 142 341 567
1130 142 378 610
1220 142 418 660
1320 142 418 760
1430 142 418 870
1540 142 418 980
1670 142 418 1110
1800 142 418 1240
1950 142 418 1390
2084 142 418 1524
RATES
for pid in "${pids[@]}"; do
    wait "$pid"
done
pids=()
touch "$ladder_work/output/.complete"
if [ -e "$LADDER" ]; then mv "$LADDER" "$ladder_work/previous"; fi
mv "$ladder_work/output" "$LADDER"
echo "Created ladder: $LADDER ($(ls "$LADDER" | wc -l) encodings)"
