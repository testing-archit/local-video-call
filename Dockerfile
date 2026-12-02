# syntax=docker/dockerfile:1
# Cross-compiles on the build machine's architecture, then ships a ~15 MB static binary.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/videocall ./cmd/videocall

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/videocall /videocall
EXPOSE 8080 50000/udp 50000/tcp
HEALTHCHECK --interval=30s --timeout=5s --retries=3 CMD ["/videocall", "-healthcheck"]
ENTRYPOINT ["/videocall"]
