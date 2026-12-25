FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder
WORKDIR /src
ARG TARGETOS
ARG TARGETARCH
COPY go.mod ./
COPY cmd/vprinter-relay ./cmd/vprinter-relay
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -trimpath -ldflags="-s -w" -o /out/vprinter-relay ./cmd/vprinter-relay

FROM scratch
COPY --from=builder /out/vprinter-relay /vprinter-relay
ENTRYPOINT ["/vprinter-relay"]
