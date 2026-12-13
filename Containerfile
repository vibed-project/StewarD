# stewardd container image: a static binary on distroless, non-root.
# Build: make image (podman). The web UI is embedded from
# internal/webui/dist, which is committed; Node is not needed here.
FROM docker.io/library/golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown
ENV CGO_ENABLED=0 GOFLAGS=-trimpath
RUN go build -ldflags "-s -w \
      -X github.com/vibed-project/StewarD/internal/version.Version=${VERSION} \
      -X github.com/vibed-project/StewarD/internal/version.Commit=${COMMIT} \
      -X github.com/vibed-project/StewarD/internal/version.BuildDate=${BUILD_DATE}" \
      -o /out/stewardd ./cmd/stewardd

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/stewardd /usr/local/bin/stewardd
USER 65532:65532
EXPOSE 7480
ENTRYPOINT ["/usr/local/bin/stewardd"]
CMD ["serve", "--config", "/etc/steward/config.yaml"]
