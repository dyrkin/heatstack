FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/heatstack ./cmd/heatstack
RUN mkdir /data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/heatstack /heatstack
COPY --from=build --chown=65532:65532 /data /data
# Configuration is mounted at /config; mutable state lives in /data.
VOLUME ["/data"]
ENTRYPOINT ["/heatstack"]
CMD ["-config", "/config/config.yaml"]
