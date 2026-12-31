# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH TARGETVARIANT
RUN if [ "$TARGETARCH" = arm ]; then export GOARM=${TARGETVARIANT#v}; fi; \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /plex2ceol .
# distroless has no shell, so the data directory is made here.
RUN mkdir /data

# Use the build host's certificates and account files even for ARMv6 and i386.
FROM --platform=$BUILDPLATFORM gcr.io/distroless/static-debian12:nonroot AS runtime
FROM scratch
COPY --from=runtime / /
COPY --from=build /plex2ceol /plex2ceol
# Owned by the app's user; a new named volume mounted here inherits that.
COPY --from=build --chown=65532:65532 /data /data
# Supervisor supplies BUILD_VERSION and mounts root-owned /data.
# Standalone builds keep the nonroot user.
ARG BUILD_VERSION
ARG APP_USER=${BUILD_VERSION:+0:0}
USER ${APP_USER:-65532:65532}
ENV DB_PATH=/data/plex2ceol.db
EXPOSE 6060
HEALTHCHECK CMD ["/plex2ceol", "-healthcheck"]
ENTRYPOINT ["/plex2ceol"]
