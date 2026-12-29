# Stage 1: Build the statically linked Go binary
FROM golang:1.27-alpine AS builder

# Set the working directory inside the container
WORKDIR /app

# Copy Go module files and download dependencies
COPY go.mod go.sum ./
RUN go mod download

# Copy the entire source code (including embedded data)
COPY . .

# Compile the binary with CGO disabled and strip symbols to minimize container size
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o eldamo-mcp-server .

# Stage optional quantized vector sidecar (present when scripts/deploy.sh fetches it,
# empty directory when building offline/minimal images); ensure world-readable 0644 for distroless nonroot.
RUN mkdir -p /app/optional-data && if [ -f data/eldamo-vectors.bin.gz ]; then cp data/eldamo-vectors.bin.gz /app/optional-data/ && chmod 0644 /app/optional-data/eldamo-vectors.bin.gz; fi

# Stage 2: Create a minimal, highly secure runtime container
FROM gcr.io/distroless/static-debian12:nonroot

WORKDIR /

# Copy the compiled static binary and optional vector sidecar from the builder stage
COPY --from=builder /app/eldamo-mcp-server /eldamo-mcp-server
COPY --from=builder /app/optional-data /data

# Cloud Run injects the PORT environment variable and expects the container to listen on it
EXPOSE 8080

# Run the MCP server
ENTRYPOINT ["/eldamo-mcp-server"]
