FROM golang:1.25-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags="-s -w" -o /settings-lock .

# Plain HTTP on the LAN and inside the server's network namespace: no CA
# bundle, shell or tzdata needed.
FROM scratch
COPY --from=builder /settings-lock /settings-lock
USER 65534:65534
ENTRYPOINT ["/settings-lock"]
