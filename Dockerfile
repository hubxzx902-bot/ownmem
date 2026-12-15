FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY web ./web
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ownmem ./cmd/ownmem

FROM alpine:3.21
RUN apk add --no-cache ca-certificates poppler-utils tzdata
COPY --from=build /out/ownmem /ownmem
USER 65532:65532
ENTRYPOINT ["/ownmem"]
CMD ["-container","-data","/data","-ollama","http://host.docker.internal:11434"]
