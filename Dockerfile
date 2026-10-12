FROM golang:1.25-bookworm AS builder

WORKDIR /app
COPY go.mod go.sum ./
COPY third_party/pion-webrtc/prepare.sh third_party/pion-webrtc/rtx-rtcp.patch ./third_party/pion-webrtc/
COPY third_party/livekit-sdk-svc/prepare.sh third_party/livekit-sdk-svc/dependency-descriptor.patch ./third_party/livekit-sdk-svc/
RUN sh third_party/pion-webrtc/prepare.sh && sh third_party/livekit-sdk-svc/prepare.sh && go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags="-s -w" -o /rtcbench ./cmd/rtcbench

FROM debian:bookworm-slim AS svc-encoder
RUN apt-get update && apt-get install -y --no-install-recommends \
    build-essential ca-certificates curl patch yasm
WORKDIR /libvpx
RUN curl -fsSL https://codeload.github.com/webmproject/libvpx/tar.gz/refs/tags/v1.15.2 -o source.tar.gz \
 && echo "26fcd3db88045dee380e581862a6ef106f49b74b6396ee95c2993a260b4636aa  source.tar.gz" | sha256sum -c - \
 && tar -xzf source.tar.gz --strip-components=1
COPY docker/svc-encoder/quantizer-clamp.patch /tmp/quantizer-clamp.patch
RUN patch -p1 < /tmp/quantizer-clamp.patch \
 && ./configure --disable-unit-tests --disable-docs --disable-webm-io --enable-vp9-highbitdepth \
 && make -j2

FROM debian:bookworm-slim

# ffmpeg: generates the VP9/IVF test video used by the smoke-test script.
# ca-certificates: required for HTTPS connections.
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ffmpeg \
      ca-certificates \
      curl \
      jq \
      iproute2 \
 && rm -rf /var/lib/apt/lists/*

COPY --from=builder /rtcbench /usr/local/bin/rtcbench
COPY --from=svc-encoder /libvpx/examples/vp9_spatial_svc_encoder /usr/local/bin/
COPY scripts/generate-svc-ivf.sh /usr/local/bin/

RUN mkdir -p /var/log/rtcbench /test-videos

ENTRYPOINT ["/usr/local/bin/rtcbench"]
