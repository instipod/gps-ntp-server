FROM golang:1.21-alpine AS builder

WORKDIR /app

COPY go.mod ./
RUN go mod download

COPY *.go ./

RUN CGO_ENABLED=0 GOOS=linux go build -o gps-ntp-server

FROM alpine:latest

RUN apk --no-cache add ca-certificates

WORKDIR /root/

COPY --from=builder /app/gps-ntp-server .

# NTP port
EXPOSE 123/udp

# HTTP port
EXPOSE 80/tcp

CMD ["./gps-ntp-server"]
