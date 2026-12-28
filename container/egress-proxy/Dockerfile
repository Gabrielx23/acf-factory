# syntax=docker/dockerfile:1
FROM golang:1.26-alpine AS build
ARG TARGETARCH
WORKDIR /src
COPY go.mod ./
COPY internal/egress ./internal/egress
COPY cmd/factory-egress ./cmd/factory-egress
RUN ARCH="${TARGETARCH:-$(go env GOARCH)}" && \
    CGO_ENABLED=0 GOOS=linux GOARCH="${ARCH}" go build -trimpath -ldflags="-s -w" -o /out/factory-egress ./cmd/factory-egress && \
    mkdir -p /out/run/egress && chown 65532:65532 /out/run/egress && chmod 0700 /out/run/egress

FROM scratch
COPY --from=build /out/factory-egress /factory-egress
COPY --from=build --chown=65532:65532 /out/run/egress /run/egress
USER 65532:65532
ENTRYPOINT ["/factory-egress"]
