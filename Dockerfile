# Ops-release.ai server image: the Go server and the opsrelease command line,
# plus pinned, checksum-verified terraform, opa and git, and python3, node and
# jq for application pipelines' build steps (deploy steps upload to S3 with
# `opsrelease s3 upload`, which signs its requests). Build from the
# repository root:
#   docker build -t opsrelease .
# Published as ghcr.io/smarttarun/opsrelease by .github/workflows/image.yml.
FROM golang:1.24-bookworm AS build
WORKDIR /src
COPY go.work ./
COPY core ./core
COPY enterprise ./enterprise
COPY tools ./tools
RUN cd core && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/oprelease-server ./cmd/oprelease-server \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/opsrelease ./cmd/opsrelease \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/oprelease ./cmd/oprelease

FROM debian:bookworm-slim
ARG TARGETARCH=amd64
ARG VERSION=dev
LABEL org.opencontainers.image.title="Ops-release.ai" \
      org.opencontainers.image.description="Take a customer engagement from signed scope to an audited go-live: environments, signed approvals, Terraform releases and an engagement assistant." \
      org.opencontainers.image.source="https://github.com/SmartTarun/OpsReport.ai" \
      org.opencontainers.image.version="${VERSION}"
ARG TERRAFORM_VERSION=1.9.8
ARG TERRAFORM_SHA256_amd64=186e0145f5e5f2eb97cbd785bc78f21bae4ef15119349f6ad4fa535b83b10df8
ARG TERRAFORM_SHA256_arm64=f85868798834558239f6148834884008f2722548f84034c9b0f62934b2d73ebb
ARG OPA_VERSION=0.70.0
ARG OPA_SHA256_amd64=00d114b94fdb1606a48cccdfc73c9ccdc62c38721150131ae578d5ff3df5c084
ARG OPA_SHA256_arm64=48061407a2d7b0b59440fc3a257e7bb251e9ec62f6ce7b1e45c142263ae24413
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl git unzip python3 jq nodejs \
 && rm -rf /var/lib/apt/lists/* \
 && tf_sha=$(eval echo \$TERRAFORM_SHA256_${TARGETARCH}) && opa_sha=$(eval echo \$OPA_SHA256_${TARGETARCH}) \
 && curl -fsSLo /tmp/tf.zip https://releases.hashicorp.com/terraform/${TERRAFORM_VERSION}/terraform_${TERRAFORM_VERSION}_linux_${TARGETARCH}.zip \
 && echo "${tf_sha}  /tmp/tf.zip" | sha256sum -c - \
 && unzip -q /tmp/tf.zip -d /usr/local/bin terraform && rm /tmp/tf.zip \
 && curl -fsSLo /usr/local/bin/opa https://github.com/open-policy-agent/opa/releases/download/v${OPA_VERSION}/opa_linux_${TARGETARCH}_static \
 && echo "${opa_sha}  /usr/local/bin/opa" | sha256sum -c - && chmod +x /usr/local/bin/opa \
 && useradd --system --uid 10001 --home /var/lib/oprelease --create-home oprelease
COPY --from=build /out/ /usr/local/bin/
USER oprelease
ENV OPRELEASE_DATA_DIR=/var/lib/oprelease OPRELEASE_ADDR=:8080 CHECKPOINT_DISABLE=1
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=3s CMD curl -fsS http://localhost:8080/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/oprelease-server"]
