# syntax=docker/dockerfile:1.7
# Pengpai Backup — Linux/Docker management-page image (native.6 Go backend)
#
# This image intentionally provides the redesigned local management page/API:
#   http://127.0.0.1:8080/app/pengpai-yueqihe/
# It does not include the Windows desktop shell, tray icon, Xiaomi phone
# protocol runtime, or SMB helper. PENGPAI_SMB=off keeps this image a small,
# single-process web service.

FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS builder

ARG TARGETARCH=amd64
WORKDIR /build/native-win
COPY native-win/src ./src

RUN cd src && \
    CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH}" \
    go build -trimpath -buildvcs=false -ldflags="-s -w" \
      -o /out/pengpai-web .

FROM debian:bookworm-slim

RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl && \
    rm -rf /var/lib/apt/lists/* && \
    groupadd --system --gid 10001 pengpai && \
    useradd --system --uid 10001 --gid pengpai --home-dir /data \
      --shell /usr/sbin/nologin pengpai && \
    install -d -o pengpai -g pengpai /data /data/share

COPY --from=builder /out/pengpai-web /usr/local/bin/pengpai-web

ENV PENGPAI_NO_BROWSER=1 \
    PENGPAI_SMB=off \
    PENGPAI_CSRF=true

VOLUME ["/data"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD curl -fsS http://127.0.0.1:8080/healthz >/dev/null || exit 1

USER pengpai
ENTRYPOINT ["/usr/local/bin/pengpai-web"]
CMD ["--data-dir", "/data", \
     "--share-dir", "/data/share", \
     "--listen", "0.0.0.0:8080", \
     "--no-browser", "--csrf=true"]
