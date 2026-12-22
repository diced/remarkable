FROM --platform=$BUILDPLATFORM node:24-bookworm-slim AS web
WORKDIR /src
COPY site/package.json site/pnpm-lock.yaml site/pnpm-workspace.yaml ./
COPY site/patches/ ./patches/
RUN corepack pnpm install --frozen-lockfile
COPY site/ ./
RUN corepack pnpm build && corepack pnpm build:renderer

# Only external Node imports are production dependencies. Browser packages
# and the bundled PDF writer are already compiled into the two web outputs.
# Install the renderer's native canvas for the target architecture.
FROM --platform=$BUILDPLATFORM node:24-bookworm-slim AS renderer
WORKDIR /opt/rmcsv-renderer
COPY site/package.json site/pnpm-lock.yaml site/pnpm-workspace.yaml ./
COPY site/patches/ ./patches/
ARG TARGETARCH
RUN case "$TARGETARCH" in amd64) cpu=x64 ;; arm64) cpu=arm64 ;; *) exit 1 ;; esac && \
    printf '\nsupportedArchitectures:\n  cpu: [%s]\n  os: [linux]\n  libc: [glibc]\n' "$cpu" >> pnpm-workspace.yaml && \
    corepack pnpm install --frozen-lockfile --prod --ignore-scripts && \
    test -d node_modules/.pnpm/@napi-rs+canvas-linux-"$cpu"-gnu@*

# The stateless Find worker uses the desktop matcher with no Cargo dependencies.
FROM --platform=$BUILDPLATFORM rust:1-slim-bookworm AS search
WORKDIR /src
COPY search/ search/
ARG TARGETARCH
RUN case "$TARGETARCH" in \
        amd64) target=x86_64-unknown-linux-musl ;; \
        arm64) target=aarch64-unknown-linux-musl ;; \
        *) exit 1 ;; \
    esac && \
    rustup target add "$target" && \
    rustc --edition=2024 -O --target "$target" -C linker=rust-lld -C link-self-contained=yes \
        -C panic=abort -C strip=symbols search/main.rs -o /src/search-worker

FROM --platform=$BUILDPLATFORM golang:1.26.10-alpine AS compiler
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
COPY go.mod go.sum ./
COPY cmd/rmcsv/ cmd/rmcsv/
COPY internal/relay/ internal/relay/
COPY internal/wire/ internal/wire/
ARG TARGETOS
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/rmcsv ./cmd/rmcsv && \
    mkdir -p -m 0700 /layout/data

FROM node:24-bookworm-slim
COPY --from=renderer /opt/rmcsv-renderer/node_modules/ /opt/rmcsv-renderer/node_modules/
COPY --from=web /src/renderer-dist/ /opt/rmcsv-renderer/renderer-dist/
COPY --from=search /src/search-worker /opt/rmcsv-renderer/renderer-dist/search
COPY --from=compiler /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=web /src/dist/ /www/
COPY --from=compiler --chown=10001:10001 /layout/ /
COPY --from=compiler /out/rmcsv /usr/local/bin/rmcsv
USER 10001:10001
EXPOSE 8081
ENTRYPOINT ["/usr/local/bin/rmcsv"]
CMD ["serve"]
