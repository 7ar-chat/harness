# syntax=docker/dockerfile:1
# =============================================================================
# Sandbox images (OPENSANDBOX_IMAGE), pre-baked so a new sandbox does no package
# install at start. OpenSandbox injects execd at runtime; these images only
# provide the toolchain the agent's `execute_command` relies on. Two targets
# share their layers:
#
#   base    What every sandbox needs (docs/sandbox-adapters.md, section 3): bash,
#           GNU coreutils, findutils, util-linux, python3, ripgrep (search_files),
#           git, tar/gzip (workspace checkpoints), curl, file, unzip, column, pkill.
#   dev     base plus what a coding task needs to build and test a repository: the Go toolchain (go, gofmt,
#           vet), Node 22 + npm, make and a C compiler. Without it a task on a Go repository cannot run gofmt
#           or the tests, and its pull request fails CI on what it could have caught (the account default
#           snapshot of Daytona and the default templates of the other providers have none of these).
#
# Build (from this directory):
#   docker build --target base   -t harness-sandbox:base   .
#   docker build --target dev    -t harness-sandbox:dev    .   (Daytona: daytona snapshot create harness-dev --image ...,
#                                                              then DAYTONA_SNAPSHOT=harness-dev)
#   (a plain `docker build .` builds the last target, dev)
#
# Behind a TLS-intercepting proxy or with a private mirror, without editing this file:
#   - drop the extra CA certificates (*.crt) into ./certs/
#   - --build-arg PIP_INDEX_URL=… --build-arg NPM_REGISTRY=…
#   - --build-arg NODE_IMAGE=… --build-arg PYTHON_IMAGE=… for mirrored base images
# =============================================================================
ARG NODE_IMAGE=node:22-bookworm
ARG PYTHON_IMAGE=python:3.11-slim-bookworm
ARG GO_IMAGE=golang:1.26-bookworm
FROM ${NODE_IMAGE} AS node
FROM ${GO_IMAGE} AS gotoolchain

# -----------------------------------------------------------------------------
# base
# -----------------------------------------------------------------------------
FROM ${PYTHON_IMAGE} AS base
ARG PIP_INDEX_URL=

USER root
ENV DEBIAN_FRONTEND=noninteractive \
    PIP_NO_CACHE_DIR=1 \
    PIP_DISABLE_PIP_VERSION_CHECK=1 \
    SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt \
    REQUESTS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt

# Extra CA certificates (corporate proxy, private registry): any *.crt in ./certs/
COPY certs/ /usr/local/share/ca-certificates/extra/

# The shell tools the agent reaches for: ripgrep (search_files), git (workspace checkpoints),
# file (type / encoding checks), unzip, column (bsdextrautils), pkill (procps). bash, GNU
# coreutils, findutils, util-linux (setsid), tar and gzip come with the Debian base.
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ripgrep git curl ca-certificates \
        file unzip bsdextrautils procps \
    && update-ca-certificates \
    && rm -rf /var/lib/apt/lists/*

# Fail the build if a tool the protocol scripts need is missing or is not the GNU one.
RUN bash --version >/dev/null && python3 --version >/dev/null \
    && realpath -m -z /a/../b | tr '\0' '\n' | grep -qx /b \
    && stat -c '%s %Y' /etc/hostname >/dev/null && echo x | base64 -w0 >/dev/null \
    && touch /tmp/.a && mv -f -T /tmp/.a /tmp/.b && rm /tmp/.b \
    && find /tmp -mmin -1 -name nothing -delete && setsid true && sleep 0.1 \
    && tail -c 1 /etc/hostname >/dev/null && head -c 1 /etc/hostname >/dev/null \
    && git --version && curl --version >/dev/null && rg --version >/dev/null && tar --version >/dev/null \
    && gzip --version >/dev/null && file --version >/dev/null && pkill --version >/dev/null \
    && unzip -v >/dev/null && echo a | column -t >/dev/null

WORKDIR /workspace

# -----------------------------------------------------------------------------
# dev: base plus the toolchains a coding task builds and tests with
# -----------------------------------------------------------------------------
FROM base AS dev
RUN apt-get update \
    && apt-get install -y --no-install-recommends build-essential make \
    && rm -rf /var/lib/apt/lists/*
COPY --from=gotoolchain /usr/local/go /usr/local/go
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /usr/local/lib/node_modules /usr/local/lib/node_modules
RUN ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
    && ln -s ../lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx
ENV GOPATH=/root/go \
    PATH=/usr/local/go/bin:/root/go/bin:$PATH
# Fail the build if a tool a task needs is missing.
RUN go version && gofmt -h 2>&1 | grep -q usage && node --version && npm --version && make --version >/dev/null && gcc --version >/dev/null
