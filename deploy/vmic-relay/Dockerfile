# vmic-relay — one binary, signaling and TURN (Spec 04 §4.3).
#
# Uses BuildKit cross-compilation ($BUILDPLATFORM -> $TARGETOS/$TARGETARCH)
# so linux/amd64 and linux/arm64 build natively without slow QEMU emulation.
#
# Build context must be the repository root:
#   docker build -f deploy/vmic-relay/Dockerfile -t vmic-relay .
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src

ARG TARGETOS=linux
ARG TARGETARCH=amd64

# Only the module files first, so a source change does not refetch dependencies.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/vmic-relay ./cmd/vmic-relay

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/vmic-relay /usr/local/bin/vmic-relay

# 8443 signaling (TCP), 3478 STUN/TURN (UDP), 49152-49252 media relay (UDP).
EXPOSE 8443/tcp
EXPOSE 3478/udp
EXPOSE 49152-49252/udp

USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/vmic-relay"]
