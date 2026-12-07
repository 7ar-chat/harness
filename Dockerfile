# harness-web: the team web app (API + embedded React UI).
FROM node:22-bookworm-slim AS web
WORKDIR /src
COPY web/package.json web/package-lock.json web/
RUN cd web && npm ci
COPY web web
# vite builds into ../hosts/httpapi/ui, which the Go binary embeds
RUN mkdir -p hosts/httpapi && cd web && npm run build

FROM golang:1.26-bookworm AS build
WORKDIR /src
# The two modules (the root one and app/, which replaces the root with the checkout) are needed to resolve dependencies.
COPY go.mod go.sum go.work go.work.sum ./
COPY app/go.mod app/go.sum* app/
RUN go mod download
COPY . .
COPY --from=web /src/hosts/httpapi/ui hosts/httpapi/ui
RUN cd app && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/harness-web ./cmd/harness-web

FROM debian:bookworm-slim
# What the coding agent's local sandbox needs: a shell, git (project clones) and the usual tools.
RUN apt-get update && apt-get install -y --no-install-recommends \
      bash ca-certificates git ripgrep python3 curl openssh-client \
    && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/harness-web /usr/local/bin/harness-web
ENV HOME=/root LOCAL_STATE_DIR=/data/state
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["harness-web"]
CMD ["-local", "-addr", "0.0.0.0:8080"]
