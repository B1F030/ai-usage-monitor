# Hub image: static Go binary on distroless, running as non-root.
FROM node:22-alpine AS web
WORKDIR /web
RUN corepack enable
COPY web/package.json web/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /web/dist web/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X github.com/B1F030/ai-usage-monitor/internal/version.Version=${VERSION}" \
      -o /out/aum ./cmd/ai-usage-monitor
RUN ln -s aum /out/ai-monitor

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/ /usr/local/bin/
COPY deploy/agent-release/ /opt/ai-monitor/agent-release/
COPY LICENSE THIRD_PARTY_NOTICES.md TRADEMARKS.md README.md /usr/share/doc/ai-usage-monitor/
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/aum"]
CMD ["serve"]
