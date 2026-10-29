FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/statsservice ./cmd/statsservice

# root is required: AF_PACKET (CAP_NET_RAW), host /proc and docker.sock
FROM gcr.io/distroless/static-debian12
COPY --from=build /out/statsservice /statsservice
EXPOSE 8777
ENTRYPOINT ["/statsservice"]
