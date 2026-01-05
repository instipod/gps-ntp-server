FROM golang:1.24-alpine AS builder

WORKDIR /app

COPY go.mod ./
RUN go mod download

COPY *.go ./

RUN CGO_ENABLED=0 GOOS=linux go build -o gps-ntp-server

FROM scratch

COPY --from=builder /app /app

# NTP port
EXPOSE 123/udp

# HTTP port
EXPOSE 80/tcp

CMD ["/app/gps-ntp-server"]
