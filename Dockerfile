# Build stage
FROM golang:1.25-alpine AS builder
ARG VERSION=0.2.1
WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-X rectifierr/internal/app.Version=${VERSION}" -o rectifierr ./cmd/rectifierr

# Final Stage
FROM alpine:3.20
RUN apk add --no-cache mkvtoolnix && mkdir -p /data
ENV CONFIG_PATH=/data \
    LOG_FILE=/data/rectifierr.log \
    DESKTOP_OPEN=false \
    ALLOW_SHUTDOWN=false
COPY --from=builder /app/rectifierr /rectifierr
EXPOSE 8080
ENTRYPOINT ["/rectifierr"]
