# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.26.4-alpine AS build

ARG TARGETOS
ARG TARGETARCH
ARG VERSION

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/muxcat ./cmd/muxcat

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/muxcat /usr/local/bin/muxcat

ENTRYPOINT ["/usr/local/bin/muxcat"]
