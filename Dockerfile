FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY web ./web
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ownmem .

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/ownmem /ownmem
USER 65532:65532
ENTRYPOINT ["/ownmem"]
CMD ["-container","-data","/data","-ollama","http://host.docker.internal:11434"]
