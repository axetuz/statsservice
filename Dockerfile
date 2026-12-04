# Build on the builder's own platform and cross-compile (CGO is off):
# building an arm64 image on amd64 needs no QEMU emulation.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
WORKDIR /src

# Low-memory defaults for building on a small VPS: one package at a time
# (peak ~250 MB instead of up to ~1.5 GB with parallel compiles) and a more
# aggressive compiler GC.
# On a bigger machine: --build-arg BUILD_JOBS=4 --build-arg BUILD_GOGC=100
ARG BUILD_JOBS=1
ARG BUILD_GOGC=50
ENV CGO_ENABLED=0 GOFLAGS=-p=${BUILD_JOBS} GOGC=${BUILD_GOGC}

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY . .
ARG TARGETOS TARGETARCH
# Module and build caches survive between builds: a rebuild recompiles only
# changed packages, not grpc/protobuf every time.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/statsservice ./cmd/statsservice

# root is required: AF_PACKET (CAP_NET_RAW), host /proc and docker.sock
FROM gcr.io/distroless/static-debian12
COPY --from=build /out/statsservice /statsservice
EXPOSE 8777
ENTRYPOINT ["/statsservice"]
