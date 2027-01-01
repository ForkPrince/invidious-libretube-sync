FROM golang:1.24-alpine AS build

WORKDIR /app

COPY go.mod ./
COPY src ./src

RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /invidious-libretube-sync ./src && mkdir -p /data

FROM scratch

COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /invidious-libretube-sync /invidious-libretube-sync
COPY --from=build --chown=65534:65534 /data /data

ENV DATA_FILE=/data/data.json LISTEN_ADDR=:8080

USER 65534:65534

EXPOSE 8080

VOLUME ["/data"]

HEALTHCHECK --interval=30s --timeout=5s CMD ["/invidious-libretube-sync", "healthcheck"]

ENTRYPOINT ["/invidious-libretube-sync"]