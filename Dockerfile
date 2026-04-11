# Build stage
FROM golang:1.22-alpine AS builder
WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download
COPY main.go ./

RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o rectifiarr main.go

# Final Stage
FROM scratch
COPY --from=builder /app/rectifiarr /rectifiarr
ENTRYPOINT ["/rectifiarr"]
