FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY web ./web
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/verblore ./cmd/verblore

FROM alpine:3.21
RUN apk add --no-cache ca-certificates poppler-utils tzdata
COPY --from=build /out/verblore /verblore
RUN ln -s /verblore /ownmem
USER 65532:65532
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["/verblore", "-healthcheck", "-port", "17836"]
ENTRYPOINT ["/verblore"]
CMD ["-container","-data","/data","-ollama","http://host.docker.internal:11434","-backup-interval","24h","-backup-keep","7"]
