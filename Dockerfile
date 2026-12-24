# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /plex2ceol .
# distroless has no shell, so the data directory is made here.
RUN mkdir /data

# distroless/static has the CA certificates that an https Plex needs.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /plex2ceol /plex2ceol
# Owned by the app's user; a new named volume mounted here inherits that.
COPY --from=build --chown=65532:65532 /data /data
ENV DB_PATH=/data/plex2ceol.db
EXPOSE 6060
HEALTHCHECK CMD ["/plex2ceol", "-healthcheck"]
ENTRYPOINT ["/plex2ceol"]
