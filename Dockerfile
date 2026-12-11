# syntax=docker/dockerfile:1
#
# whats-bridge daemon image: a static Go binary plus ffmpeg and whisper.cpp. The MCP
# server keeps running on the host, started by each agent (whats-bridge mcp).
#
# Stages:
#   1. build          static binary (CGO_ENABLED=0), dashboard embedded with go:embed
#   2. whisper-build  whisper-cli built from source, CPU only
#   3. runtime        debian slim with ffmpeg, whisper-cli and the binary, non-root
#
# Exposing the API: the daemon binds 127.0.0.1 only. Inside a container that is the
# container's own loopback, unreachable through Docker's port forwarding, so the image sets
# WA_BRIDGE_BIND=0.0.0.0, an override honored only for containers. The port must still be
# published on the host loopback only ("127.0.0.1:7790:7790" in docker-compose.yml), so
# nothing outside the host can reach the daemon.

ARG GO_VERSION=1.26
ARG DEBIAN_RELEASE=bookworm

# ---------------------------------------------------------------------------
# Stage 1: build
# ---------------------------------------------------------------------------
FROM golang:${GO_VERSION}-${DEBIAN_RELEASE} AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/whats-bridge ./cmd/whats-bridge

# ---------------------------------------------------------------------------
# Stage 2: whisper-build
# ---------------------------------------------------------------------------
FROM debian:${DEBIAN_RELEASE}-slim AS whisper-build

ARG WHISPER_CPP_TAG=v1.8.4

RUN apt-get update && apt-get install -y --no-install-recommends \
      build-essential cmake git ca-certificates \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /src
RUN git clone --depth 1 --branch ${WHISPER_CPP_TAG} \
      https://github.com/ggml-org/whisper.cpp.git whisper.cpp

WORKDIR /src/whisper.cpp
# CPU only: there is no Metal on Linux, so transcription here is much slower than the
# native whisper-cli on a Mac. On arm64 a single -march is pinned because ggml's CPU
# autodetection mixes NEON targets that GCC 12 refuses to inline.
ARG TARGETARCH
RUN ARCH_FLAGS=""; \
    if [ "$TARGETARCH" = "arm64" ]; then ARCH_FLAGS="-DGGML_CPU_ARM_ARCH=armv8.2-a+fp16"; fi; \
    cmake -B build -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=ON \
      -DGGML_NATIVE=OFF $ARCH_FLAGS \
    && cmake --build build --config Release -j"$(nproc)" --target whisper-cli

RUN mkdir -p /out/bin /out/lib \
    && cp build/bin/whisper-cli /out/bin/ \
    && find build \( -name 'libggml*.so*' -o -name 'libwhisper*.so*' \) -exec cp -P {} /out/lib/ \;

# ---------------------------------------------------------------------------
# Stage 3: runtime
# ---------------------------------------------------------------------------
FROM debian:${DEBIAN_RELEASE}-slim AS runtime

RUN apt-get update && apt-get install -y --no-install-recommends \
      ffmpeg libgomp1 ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/*

COPY --from=whisper-build /out/bin/whisper-cli /usr/local/bin/whisper-cli
COPY --from=whisper-build /out/lib/ /usr/local/lib/
RUN ldconfig
COPY --from=build /out/whats-bridge /usr/local/bin/whats-bridge

RUN groupadd --system --gid 10001 whats-bridge \
    && useradd --system --uid 10001 --gid whats-bridge --home-dir /data --no-create-home whats-bridge \
    && mkdir -p /data && chown whats-bridge:whats-bridge /data && chmod 700 /data

ENV WA_BRIDGE_HOME=/data \
    WA_BRIDGE_PORT=7790 \
    WA_BRIDGE_BIND=0.0.0.0 \
    WHISPER_BIN=/usr/local/bin/whisper-cli \
    FFMPEG_BIN=/usr/bin/ffmpeg

USER whats-bridge
WORKDIR /data
VOLUME /data
EXPOSE 7790

# status -quiet exits 0 only when GET /health answers on 127.0.0.1.
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD ["whats-bridge", "status", "-quiet"]

STOPSIGNAL SIGTERM
CMD ["whats-bridge", "daemon"]
