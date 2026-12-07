# Build stage
FROM golang:1.25-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags="-s -w" -o /opsbot ./cmd/opsbot

# Runtime stage. Debian bookworm to match the Pi host: its journalctl
# (systemd 252) reads the host's journal files, and smartctl reads SMART.
# smartctl gets CAP_SYS_RAWIO as a file capability so it works for the
# non-root user; compose must still cap_add SYS_RAWIO to allow it.
FROM debian:bookworm-slim
RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates tzdata systemd smartmontools libcap2-bin && \
    setcap cap_sys_rawio+ep /usr/sbin/smartctl && \
    apt-get purge -y libcap2-bin && apt-get autoremove -y && \
    rm -rf /var/lib/apt/lists/* && \
    useradd -u 1000 -M -s /usr/sbin/nologin alert
COPY --from=builder /opsbot /opsbot
USER alert
WORKDIR /data
EXPOSE 8088
ENTRYPOINT ["/opsbot"]
CMD ["-addr", ":8088", "-db", "/data/opsbot.db"]
