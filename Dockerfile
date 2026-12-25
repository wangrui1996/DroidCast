ARG NODE_VERSION=22
ARG GO_VERSION=1.26
ARG SCRCPY_VERSION=2.7
ARG DEBIAN_VERSION=bookworm
FROM --platform=$BUILDPLATFORM node:${NODE_VERSION}-bookworm-slim AS web-builder
WORKDIR /build/web
COPY web/package.json web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-bookworm AS go-builder
WORKDIR /build/server
COPY server/go.mod server/go.sum ./
RUN go mod download
COPY server/ ./
FROM go-builder AS linux-builder
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build -trimpath -ldflags='-s -w' -o /output/droidcast ./cmd/server
FROM go-builder AS windows-builder
RUN --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o /output/droidcast.exe ./cmd/server

FROM --platform=$BUILDPLATFORM debian:${DEBIAN_VERSION}-slim AS downloader
RUN apt-get update && apt-get install -y --no-install-recommends curl ca-certificates unzip zip && rm -rf /var/lib/apt/lists/*
FROM downloader AS scrcpy-downloader
ARG SCRCPY_VERSION
WORKDIR /output/scrcpy
RUN set -eu; base="https://github.com/Genymobile/scrcpy/releases/download/v${SCRCPY_VERSION}"; file="scrcpy-server-v${SCRCPY_VERSION}"; \
    curl -fL --retry 3 "$base/$file" -o "$file"; \
    curl -fL --retry 3 "$base/SHA256SUMS.txt" -o SHA256SUMS.txt; \
    grep -E "[[:space:]]\\*?${file}$" SHA256SUMS.txt > selected.sha256; \
    sha256sum -c selected.sha256; rm SHA256SUMS.txt selected.sha256; \
    printf '%s\n' "$SCRCPY_VERSION" > version.txt

FROM downloader AS adb-downloader
COPY scripts/download-adb.sh /scripts/download-adb.sh
FROM adb-downloader AS linux-adb
ARG TARGETARCH
ARG ADB_LINUX_URL=https://dl.google.com/android/repository/platform-tools-latest-linux.zip
ARG ADB_LINUX_SHA256=""
RUN sh /scripts/download-adb.sh linux "$TARGETARCH" "$ADB_LINUX_URL" "$ADB_LINUX_SHA256"
FROM adb-downloader AS windows-adb
ARG ADB_WINDOWS_URL=https://dl.google.com/android/repository/platform-tools-latest-windows.zip
ARG ADB_WINDOWS_SHA256=""
RUN sh /scripts/download-adb.sh windows amd64 "$ADB_WINDOWS_URL" "$ADB_WINDOWS_SHA256"

FROM downloader AS package-base
WORKDIR /package
COPY --from=web-builder /build/web/dist/ web/dist/
COPY --from=scrcpy-downloader /output/scrcpy/ scrcpy/
COPY deploy/ /scripts/deploy/
COPY scripts/package.sh /scripts/package.sh
COPY .env.example /package/.env.example
FROM package-base AS windows-package
COPY --from=windows-builder /output/droidcast.exe /package/
COPY --from=windows-adb /output/adb/ /package/adb/
RUN sh /scripts/package.sh windows amd64
FROM scratch AS release-windows
COPY --from=windows-package /release/ /
FROM package-base AS linux-package
ARG TARGETARCH
COPY --from=linux-builder /output/droidcast /package/
COPY --from=linux-adb /output/adb/ /package/adb/
RUN sh /scripts/package.sh linux "$TARGETARCH"
FROM scratch AS release-linux
COPY --from=linux-package /release/ /

# Keep runtime last for direct Docker builds.
FROM debian:${DEBIAN_VERSION}-slim AS runtime
ARG SCRCPY_VERSION
ENV TZ=Asia/Shanghai \
    LISTEN_ADDR=0.0.0.0:8080 \
    DATABASE_PATH=/data/droidcast.db \
    ADB_PATH=/opt/adb/adb \
    SCRCPY_VERSION=${SCRCPY_VERSION} \
    SCRCPY_SERVER_PATH=/opt/scrcpy/scrcpy-server-v${SCRCPY_VERSION}
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tzdata libusb-1.0-0 libstdc++6 && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY --from=linux-builder /output/droidcast /app/droidcast
COPY --from=web-builder /build/web/dist/ /app/web/dist/
COPY --from=linux-adb /output/adb/ /opt/adb/
COPY --from=scrcpy-downloader /output/scrcpy/ /opt/scrcpy/
ENV LD_LIBRARY_PATH=/opt/adb/lib
RUN mkdir -p /data /root/.android && /opt/adb/adb version
EXPOSE 8080
ENTRYPOINT ["/app/droidcast"]
