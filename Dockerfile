FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS go-build

ARG TARGETOS
ARG TARGETARCH

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o /chatgpt2api .

FROM debian:bookworm-slim AS app

ARG MUSE2API_BUILD_SHA=8cf30a576a2c21d9a21daf4c28e4ae8d7bf9bea0
ENV DEBIAN_FRONTEND=noninteractive \
    PYTHONUNBUFFERED=1 \
    MUSE2API_BUILD_SHA=$MUSE2API_BUILD_SHA \
    MUSE2API_HOME=/app/data/muse \
    MUSE2API_DATA_DIR=/app/data/muse/data \
    MUSE2API_MEDIA_DIR=/app/data/muse-media \
    MUSE2API_HOST=127.0.0.1 \
    MUSE2API_PORT=18610 \
    MUSE2API_CHROMIUM=/usr/bin/chromium \
    MUSE2API_CDP_PORT=19210 \
    PORT=3000 \
    BIND_ADDR=127.0.0.1

LABEL org.opencontainers.image.revision=$MUSE2API_BUILD_SHA

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates chromium curl ffmpeg fonts-freefont-ttf \
        fonts-wqy-zenhei nginx procps python3 python3-pip supervisor tini \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app
COPY --from=go-build /chatgpt2api ./chatgpt2api
COPY web ./web
COPY VERSION ./
COPY config.example.yaml ./config.yaml
COPY muse2api ./muse2api
RUN python3 -m pip install --no-cache-dir --break-system-packages -r muse2api/requirements.txt \
    && mkdir -p /app/data/muse/data /app/data/muse-media /app/data/muse/data/downloads /root/muse2api-profiles \
    && rm -f /etc/nginx/sites-enabled/default

COPY docker/nginx.conf /etc/nginx/nginx.conf
RUN nginx -t -c /etc/nginx/nginx.conf
COPY docker/supervisord.conf /etc/supervisor/conf.d/chatgpt2api.conf
COPY docker/start.sh /usr/local/bin/chatgpt2api-start
RUN chmod 0755 /usr/local/bin/chatgpt2api-start

VOLUME ["/app/data"]
EXPOSE 80

HEALTHCHECK --interval=5s --timeout=8s --start-period=60s --retries=6 \
    CMD curl --fail --silent --show-error --connect-timeout 1 --max-time 3 http://127.0.0.1/version >/dev/null \
        && curl --fail --silent --show-error --connect-timeout 1 --max-time 3 http://127.0.0.1/muse/healthz >/dev/null \
        || exit 1

ENTRYPOINT ["/usr/bin/tini", "--"]
CMD ["/usr/local/bin/chatgpt2api-start"]
