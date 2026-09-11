# syntax=docker/dockerfile:1
FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH:-amd64} go build -buildvcs=false -ldflags "-s -w" -trimpath -o /out/internal-user-cli ./cmd/internal-user-cli && \
    CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH:-amd64} go build -buildvcs=false -ldflags "-s -w" -trimpath -o /out/internal-user-admin ./cmd/internal-user-admin

FROM alpine:3.21
RUN adduser -D -u 65532 testuser
COPY --from=build /out/internal-user-cli /usr/local/bin/internal-user-cli
COPY --from=build /out/internal-user-admin /usr/local/bin/internal-user-admin
RUN mkdir -p /home/testuser/.config/sealos/internal-user-cli && \
    mkdir -p /home/testuser/.config/sealos/internal-user-admin && \
    chown -R testuser:testuser /home/testuser
USER testuser
WORKDIR /home/testuser
ENTRYPOINT ["/bin/sh", "-c", "echo 'CLI tools ready. Run: internal-user-cli --help'; tail -f /dev/null"]
