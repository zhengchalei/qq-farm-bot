# syntax=docker/dockerfile:1
# Farm daemon image: multi-stage Go build with the official TSDK wasm and game tables baked in.
ARG GO_IMAGE=golang:1.26-alpine
ARG RUNTIME_IMAGE=alpine:3.20
FROM ${GO_IMAGE} AS build
ENV GOPROXY=https://goproxy.cn,direct \
    CGO_ENABLED=0 \
    GOOS=linux
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY web ./web
RUN go build -trimpath -ldflags="-s -w" -o /out/farmd ./cmd/farmd

FROM ${RUNTIME_IMAGE}
# TLS roots are shipped in the image so HTTPS works even when Alpine package mirrors are unreachable.
# Timezone data is embedded in the binary via time/tzdata.
ENV TZ=Asia/Shanghai \
    PORT=3000 \
    FARM_DATA_DIR=/app/data \
    GAME_CONFIG_DIR=/app/gameConfig \
    TSDK_WASM_PATH=/app/assets/tsdk.wasm \
    SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt
WORKDIR /app
COPY --from=build /out/farmd /app/farmd
COPY deploy/cacert.pem /etc/ssl/certs/ca-certificates.crt
COPY assets ./assets
COPY gameConfig ./gameConfig
RUN mkdir -p /app/data
EXPOSE 3000
CMD ["/app/farmd", "serve"]
