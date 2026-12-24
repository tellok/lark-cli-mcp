# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS adapter
ARG TARGETOS TARGETARCH LARK_VERSION LARK_REVISION
WORKDIR /src
COPY go.mod main.go docs.go history.go http.go skills.go descriptions.go cli.go cli_jobs.go command_catalog.go process_unix.go process_other.go ./
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags "-s -w -X main.version=$LARK_VERSION -X main.cliVersion=$LARK_VERSION -X main.cliRevision=$LARK_REVISION" \
    -o /out/lark-cli-mcp .

FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS upstream
ARG TARGETARCH LARK_VERSION LARK_REVISION
RUN apk add --no-cache ca-certificates curl git python3 py3-yaml
COPY scripts/fetch-cli.sh scripts/package_skills.py UPSTREAM-LICENSE /build/
WORKDIR /lark-source
RUN sh /build/fetch-cli.sh "$TARGETARCH" "$LARK_VERSION" /out && \
    cmp /build/UPSTREAM-LICENSE /out/LICENSE && \
    git init --quiet && \
    git fetch --quiet --depth 1 https://github.com/larksuite/cli.git \
      "refs/tags/v$LARK_VERSION:refs/tags/v$LARK_VERSION" && \
    python3 /build/package_skills.py --version "$LARK_VERSION" --revision "$LARK_REVISION" \
      --license /build/UPSTREAM-LICENSE --output /out/lark-skills.json --repo /lark-source && \
    git checkout --quiet --detach "$LARK_REVISION" && \
    CGO_ENABLED=0 LARKSUITE_CLI_BRAND=feishu LARKSUITE_CLI_CONFIG_DIR=/tmp/lark-export-config \
      go run -mod=readonly ./internal/qualitygate/cmd/manifest-export \
        --manifest-out /tmp/lark-hand-authored.json --command-index-out /out/lark-command-index.json

FROM alpine:3.23 AS catalog
ARG LARK_VERSION LARK_REVISION
RUN apk add --no-cache python3
COPY --from=upstream /out/lark-cli /out/lark-command-index.json /build/
COPY scripts/package_catalog.py /build/
RUN --network=none python3 /build/package_catalog.py --index /build/lark-command-index.json \
    --binary /build/lark-cli --version "$LARK_VERSION" --revision "$LARK_REVISION" \
    --output /lark-command-catalog.json

FROM alpine:3.23
ARG LARK_VERSION LARK_REVISION
RUN apk add --no-cache ca-certificates git openssh-client nodejs npm bash && \
    addgroup -g 65532 lark && adduser -D -H -h /data -u 65532 -G lark lark && \
    install -d -m 0700 -o 65532 -g 65532 /data && \
    touch /data/.keep && chown 65532:65532 /data/.keep
LABEL org.opencontainers.image.source="https://github.com/tellok/lark-cli-mcp" \
      org.opencontainers.image.version="$LARK_VERSION" \
      org.opencontainers.image.licenses="MIT" \
      io.github.tellok.lark-cli.revision="$LARK_REVISION"
COPY --from=upstream /out/LICENSE /licenses/lark-cli-LICENSE
COPY LICENSE /licenses/adapter-LICENSE
COPY --from=adapter /out/lark-cli-mcp /usr/local/bin/lark-cli-mcp
COPY --from=upstream /out/lark-cli /usr/local/bin/lark-cli
COPY --from=upstream /out/lark-skills.json /usr/local/share/lark-skills.json
COPY --from=catalog /lark-command-catalog.json /usr/local/share/lark-command-catalog.json
ENV HOME=/data \
    TMPDIR=/tmp \
    SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt \
    LARKSUITE_CLI_CONFIG_DIR=/data/config \
    LARKSUITE_CLI_DATA_DIR=/data/credentials \
    LARKSUITE_CLI_NO_UPDATE_NOTIFIER=1 \
    LARKSUITE_CLI_NO_SKILLS_NOTIFIER=1 \
    LARK_MCP_CATALOG=/usr/local/share/lark-command-catalog.json \
    LARK_MCP_SKILLS=/usr/local/share/lark-skills.json
EXPOSE 8080
USER 65532:65532
WORKDIR /data
ENTRYPOINT ["/usr/local/bin/lark-cli-mcp"]
