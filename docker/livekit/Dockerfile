FROM golang:1.25.10-alpine@sha256:8d22e29d960bc50cd025d93d5b7c7d220b1ee9aa7a239b3c8f55a57e987e8d45 AS livekit

RUN apk add --no-cache curl patch
WORKDIR /src
RUN curl -fsSL https://codeload.github.com/livekit/livekit/tar.gz/refs/tags/v1.8.4 -o /tmp/livekit.tar.gz \
 && echo '81e8b7c6ed90fe98f91bb0b1dd48bf254f564f3cc925ce5d25e335e2e03fd648  /tmp/livekit.tar.gz' | sha256sum -c - \
 && tar -xzf /tmp/livekit.tar.gz --strip-components=1
COPY feedback-dedup.patch /tmp/feedback-dedup.patch
RUN patch -p1 < /tmp/feedback-dedup.patch \
 && go test ./pkg/sfu/bwe/sendsidebwe -run '^TestDedup'
RUN CGO_ENABLED=0 go build -o /livekit-server ./cmd/server

FROM debian:bookworm-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends curl \
 && rm -rf /var/lib/apt/lists/*

COPY --from=livekit /livekit-server /usr/local/bin/livekit-server
COPY livekit.yaml /etc/livekit.yaml

EXPOSE 7880
EXPOSE 7881-7891/udp

HEALTHCHECK --interval=5s --timeout=5s --start-period=10s --retries=12 \
    CMD curl -so /dev/null http://localhost:7880/ 2>/dev/null || exit 1

ENTRYPOINT ["livekit-server"]
CMD ["--config", "/etc/livekit.yaml"]
