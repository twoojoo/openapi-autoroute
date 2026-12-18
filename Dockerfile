FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd cmd
COPY internal internal
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /openapi-autoroute ./cmd/openapi-autoroute

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /openapi-autoroute /openapi-autoroute
COPY LICENSE /LICENSE
USER 65532:65532
ENTRYPOINT ["/openapi-autoroute"]
