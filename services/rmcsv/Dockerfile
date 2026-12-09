FROM --platform=$BUILDPLATFORM node:24-bookworm-slim AS web
WORKDIR /src
COPY site/package.json site/pnpm-lock.yaml ./
RUN corepack pnpm install --frozen-lockfile
COPY site/ ./
RUN corepack pnpm build

FROM --platform=$BUILDPLATFORM golang:1.26.10-alpine AS compiler
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
COPY go.mod ./
COPY cmd/rmcsv/ cmd/rmcsv/
COPY internal/relay/ internal/relay/
COPY internal/wire/ internal/wire/
ARG TARGETOS
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/rmcsv ./cmd/rmcsv && \
    mkdir -p -m 0700 /layout/data && cp /usr/local/go/LICENSE /out/GO-LICENSE

FROM scratch
COPY --from=web /src/dist/ /www/
COPY --from=compiler --chown=10001:10001 /layout/ /
COPY --from=compiler /out/rmcsv /usr/local/bin/rmcsv
COPY --from=compiler /out/GO-LICENSE /usr/share/licenses/go/LICENSE
USER 10001:10001
EXPOSE 8081
ENTRYPOINT ["/usr/local/bin/rmcsv"]
CMD ["serve"]
