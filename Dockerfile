# Build stage
FROM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS builder

# Install build dependencies
RUN apk add --no-cache git make

WORKDIR /app

# Copy dependency files
COPY go.mod go.sum ./
RUN go mod download

# Copy source code
COPY . .

# Build the application: the package, not main.go alone, so every file of
# package main is in the binary (queue_close_restored.go among them).
RUN CGO_ENABLED=0 GOOS=linux go build -o skynotify-backend .

# Final stage: pinned by tag and digest (Dependabot's docker updates move
# both). It runs as a non-root user (10001) that owns nothing in the image:
# SkyNotify writes nothing to disk. Files mounted into the container (the
# access gate's Redis client certificate and key, the RabbitMQ CA) must be
# readable by uid 10001.
FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

# Install runtime dependencies and the user
# The base image still has BusyBox 1.38.0-r9; the apk upgrade takes its security
# fix (CVE-2026-124747, 1.38.0-r12 and later). Drop it once the base image has it.
RUN apk add --no-cache ca-certificates tzdata \
 && apk upgrade --no-cache busybox busybox-binsh ssl_client \
 && adduser -D -H -u 10001 -s /sbin/nologin skynotify

WORKDIR /app

# Copy the binary from the builder stage
COPY --from=builder /app/skynotify-backend .
# Copy migrations
COPY --from=builder /app/db/migrations ./db/migrations

USER 10001:10001

# Expose the application port
EXPOSE 3000

# Set environment variables. OTEL_SERVICE_NAME is the service member of
# every log line and the traces' service.name; the deployment may override it.
ENV PORT=3000 \
    OTEL_SERVICE_NAME=skynotify-backend

# The container's health check: this task is not shutting down and its
# database answers (GET /ready?gate=skip on APP_PORT, 3000 unset). No curl or
# wget needed. A Swarm service uses it unless its own Health Check replaces
# it; the values and why are in docs/health-and-shutdown.md.
HEALTHCHECK --interval=10s --timeout=5s --start-period=60s --start-interval=2s --retries=6 \
  CMD ["/app/skynotify-backend", "healthcheck"]

# Run the application. On SIGTERM it drains and stops within 25 s: give the
# service a stop grace period of 30 s (docs/health-and-shutdown.md).
CMD ["./skynotify-backend"]
