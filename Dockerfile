# Build stage
FROM golang:1.25-alpine AS builder
WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o rectifierr ./cmd/rectifierr

# Final Stage
FROM alpine:3.20
RUN apk add --no-cache mkvtoolnix && mkdir -p /data /media
ENV CONFIG_PATH=/data \
    LOG_FILE=/data/rectifierr.log \
    MEDIA_PATH=/media \
    MEDIA_PATH_EDITABLE=false
COPY --from=builder /app/rectifierr /rectifierr
ENTRYPOINT ["/rectifierr"]
