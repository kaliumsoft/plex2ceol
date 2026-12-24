# Optional Home Assistant app

Docker Compose is the primary plex2ceol installation. This app package lets
Home Assistant OS / Hass.io users install the same player through Supervisor.
Home Assistant Container users should use Docker Compose instead.

## Install

1. Open Settings > Apps > Install app (called Add-ons on older versions).
2. Open the menu, select Repositories, and add
   `https://github.com/kaliumsoft/plex2ceol`.
3. Find plex2ceol in that repository and install it. Supervisor downloads the
   prebuilt image for your machine.
4. Open Configuration. Set `PLEX_URL` and `PLEX_TOKEN` as described in the
   main [README](README.md#find-your-plex-token).
5. Optionally set `CEOL_HOST` to the CEOL's IP address or hostname. Leave it
   empty for UPnP discovery. Leave `PUBLIC_URL` empty for automatic selection,
   or set it to `http://HOME_ASSISTANT_LAN_IP:6060` if needed.
6. Save, start the app, and select Open Web UI. Enable Start on boot if wanted.

If the repository was added before a metadata update, use the app store menu
to check for updates, then reload the store.

The app supports amd64 and aarch64. It uses host networking for UPnP discovery
and for the CEOL to fetch audio. TCP port 6060 must be free. Avoid running the
Compose player and this app against the same CEOL at the same time.

## Storage and logs

The queue and play history live in `/data/plex2ceol.db`, in the app's persistent
storage. Include this app in Home Assistant backups. It starts stopped after a
restart. Playback diagnostics appear on the app's Log tab.

This optional package runs as root inside its container so it can write to
Supervisor's root-owned `/data` mount. The regular Compose image runs as a
nonroot user. The app needs no Home Assistant API access or privileged mode.

## Web interface

Open Web UI opens the player at `http://HOME_ASSISTANT_LAN_IP:6060`.
This initial package uses a direct LAN web interface. It does not provide
Home Assistant ingress, dashboard entities, or automation actions.

The player has no login. Anyone on your LAN who can reach port 6060 can control
playback. Do not expose that port to the internet.

## Status

The optional Home Assistant package is experimental. It requires installation
verification on a real Supervisor system. Docker Compose remains fully supported.

## Image publishing

The container image workflow builds `linux/amd64` and `linux/arm64` from
our Dockerfile and publishes a single multi-architecture image to
`ghcr.io/kaliumsoft/plex2ceol-homeassistant`. Supervisor selects the architecture
and pulls the tag matching `version` in `config.yaml`.

Pushes to `master` affecting the app publish the configured version, `latest`,
and a `sha-<commit>` tag. Pull requests build both architectures without
publishing. The workflow can also be started manually. It uses GitHub's built-in
`GITHUB_TOKEN` with package write permission, with no registry password to store.

Bump `version` in `config.yaml` when shipping an app update so Supervisor offers
it to existing installations. Rebuilding the same version replaces that image
tag and does not create an update notification.

After the first publication, the GHCR package must be public so Supervisor can
pull it without credentials. A public source repository does not automatically
make a newly created GHCR package public. The package is linked to this repository
through the image's source label.

The workflow also publishes the normal nonroot image as
`ghcr.io/kaliumsoft/plex2ceol`, with the same version, `latest`, and commit tags
and both architectures. Only the Home Assistant variant receives `BUILD_VERSION`
and runs as root for its `/data` mount. Each variant has its own build cache.
Compose continues to build locally by default and does not depend on GHCR.
