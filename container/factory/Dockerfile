# syntax=docker/dockerfile:1
FROM node:22-alpine AS ui-build
WORKDIR /src/ui
COPY ui/package.json ui/package-lock.json ./
RUN npm ci
COPY ui/ ./
RUN npm run build

FROM golang:1.26-alpine AS build
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd ./cmd
COPY internal ./internal
COPY ui/embed.go ./ui/embed.go
COPY --from=ui-build /src/ui/dist ./ui/dist
RUN ARCH="${TARGETARCH:-$(go env GOARCH)}" && \
    CGO_ENABLED=0 GOOS=linux GOARCH="${ARCH}" go build -trimpath -ldflags="-s -w" -o /out/factory ./cmd/factory && \
    CGO_ENABLED=0 GOOS=linux GOARCH="${ARCH}" go build -trimpath -ldflags="-s -w" -o /out/factory-socket-proxy ./cmd/factory-socket-proxy

FROM scratch AS socket-proxy
COPY --from=build /out/factory-socket-proxy /factory-socket-proxy
USER 65532:65532
ENTRYPOINT ["/factory-socket-proxy"]

FROM alpine:3.21 AS factory
RUN apk add --no-cache ca-certificates git github-cli openssh-client && \
    mkdir -p /var/lib/factory && chown 65532:65532 /var/lib/factory && chmod 0700 /var/lib/factory
COPY --from=build /out/factory /usr/local/bin/factory
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/factory"]
CMD ["serve", "--addr", "127.0.0.1:7337", "--data-dir", "/var/lib/factory"]
