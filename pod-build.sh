podman build --platform linux/arm64 --tag gps-ntp-server -f Dockerfile
podman save gps-ntp-server > gps-ntp-server.tar
