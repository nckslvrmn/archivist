# Build stage
FROM golang:1.27-alpine AS builder

# Install build dependencies (cgo for go-sqlite3, which bundles SQLite itself)
RUN apk add --no-cache gcc musl-dev

WORKDIR /app

# Copy go mod files first for dependency caching
COPY go.mod go.sum ./

# Download dependencies (cached unless go.mod/go.sum changes)
RUN go mod download

# Copy only Go source code (cached unless .go files change)
COPY cmd/ ./cmd/
COPY internal/ ./internal/

ARG VERSION=dev

# Build the binary
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-w -s -X main.version=${VERSION}" -o archivist ./cmd/archivist

# Runtime stage
FROM alpine:latest

# Install runtime dependencies. The upgrade picks up security fixes published
# since the base image was built (an alpine:latest tag can lag its own package
# repository by weeks), which is what keeps the image scan clean.
RUN apk --no-cache upgrade && \
    apk --no-cache add ca-certificates sqlite tzdata

WORKDIR /app

# Copy binary from builder
COPY --from=builder /app/archivist .

# Copy web files directly (not from builder)
COPY web/ ./web/

# Create required directories
RUN mkdir -p /data/sources /data/config /data/temp

# Expose HTTP port
EXPOSE 8080

# Health check
HEALTHCHECK --interval=30s --timeout=10s --start-period=5s --retries=3 \
    CMD wget --no-verbose --tries=1 --spider http://localhost:8080/api/v1/system/health || exit 1

# Run the application
CMD ["./archivist"]
