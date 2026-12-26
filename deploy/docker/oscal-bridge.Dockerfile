# syntax=docker/dockerfile:1
#
# oscal-bridge.Dockerfile — the OSCAL bridge (oscal-bridge/), the Python
# compliance-trestle service atlas calls over gRPC to build audit exports.
#
# Multi-stage:
#   1. builder  — python:3.11, installs the locked dependencies into one dir
#   2. runtime  — gcr.io/distroless/python3-debian12:nonroot, no shell
#
# The builder's Python minor must match the runtime's (Debian 12 = 3.11):
# grpcio and pydantic-core ship compiled wheels.
#
# Built + published by .github/workflows/container-publish.yml on release.
# Built locally by the docker-compose self-host bundle.

# ----- Stage 1: build -----
FROM python:3.15-slim-bookworm AS builder

# Keep in the range [tool.uv] required-version pins in pyproject.toml.
COPY --from=ghcr.io/astral-sh/uv:0.14 /uv /usr/local/bin/uv

WORKDIR /src
COPY pyproject.toml uv.lock ./
COPY oscal-bridge ./oscal-bridge

# Third-party dependencies come from the root lockfile, hash-checked; the
# bridge package itself is then added without resolving anything again.
RUN uv export --frozen --no-dev --no-emit-workspace \
        --package atlas-oscal-bridge -o /tmp/requirements.txt \
    && uv pip install --python python3 --target /out/app \
        --require-hashes -r /tmp/requirements.txt \
    && uv pip install --python python3 --target /out/app --no-deps ./oscal-bridge

# ----- Stage 2: runtime -----
FROM gcr.io/distroless/python3-debian12:nonroot

COPY --from=builder /out/app /app
ENV PYTHONPATH=/app PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1

ARG VERSION=dev
ARG COMMIT=none
ARG BUILD_TIME=unknown
LABEL org.opencontainers.image.title="security-atlas-oscal-bridge"
LABEL org.opencontainers.image.description="security-atlas OSCAL bridge (compliance-trestle over gRPC)"
LABEL org.opencontainers.image.source="https://github.com/mgoodric/security-atlas"
LABEL org.opencontainers.image.licenses="Apache-2.0"
LABEL org.opencontainers.image.version="${VERSION}"
LABEL org.opencontainers.image.revision="${COMMIT}"
LABEL org.opencontainers.image.created="${BUILD_TIME}"

# gRPC. The bridge has no authentication: never publish this port.
EXPOSE 50070

ENTRYPOINT ["/usr/bin/python3", "-m", "atlas_oscal_bridge.server"]
# The server's own default is loopback; in a container atlas is another host.
CMD ["--address", "0.0.0.0:50070"]
