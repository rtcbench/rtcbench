FROM golang:1.25-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY Makefile ./
COPY internal/patchmodule ./internal/patchmodule
COPY third_party/pion-webrtc/rtx-rtcp.patch ./third_party/pion-webrtc/
COPY third_party/livekit-sdk-svc/dependency-descriptor.patch ./third_party/livekit-sdk-svc/
RUN make third_party/pion-webrtc/src/.patched third_party/livekit-sdk-svc/src/.patched && go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /bench ./cmd/bench

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends openssh-client ca-certificates \
    && rm -rf /var/lib/apt/lists/*
COPY --from=build /bench /usr/local/bin/bench
ENTRYPOINT ["bench"]
