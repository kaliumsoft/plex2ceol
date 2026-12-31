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
6. Save, start the app, and select Open Web UI. Enable Show in sidebar for direct
   access from Home Assistant. Enable Start on boot if wanted.

If the repository was added before a metadata update, use the app store menu
to check for updates, then reload the store.

The app runs on amd64 (x86_64) and aarch64 (ARM64). Images are also built for
older armhf (ARMv6), armv7 and i386 installations. Home Assistant
[ended 32-bit support in 2025.12](https://www.home-assistant.io/blog/2025/12/03/release-202512/).

The app uses host networking for UPnP discovery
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

Open Web UI embeds the player through Home Assistant ingress. It works with
Home Assistant's HTTPS connection and login. Enable Show in sidebar on the app's
Info page to add the music icon and plex2ceol entry. Existing installations must
update to version 0.1.1 or later and restart the app.

Ingress uses TCP port 8099 on the host and accepts only Supervisor's proxy at
`172.30.32.2`. The app uses host networking, so this port must be free. Port 6060
remains available for CEOL audio downloads and the existing direct LAN interface.
Browser API calls and artwork URLs are relative, so they work under the ingress
path as well as the normal Docker Compose URL.

The direct LAN interface at `http://HOME_ASSISTANT_LAN_IP:6060` still has no login.
Do not expose port 6060 to the internet. This package does not create dashboard
entities or automation actions.

## Status

The optional Home Assistant package is experimental. It requires installation
verification on a real Supervisor system. Docker Compose remains fully supported.

## Image publishing

The container image workflow builds `linux/amd64`, `linux/arm64`, `linux/arm/v6`,
`linux/arm/v7` and `linux/386` from
our Dockerfile and publishes a single multi-architecture image to
`ghcr.io/kaliumsoft/plex2ceol-homeassistant`. Supervisor selects the architecture
and pulls the tag matching `version` in `config.yaml`.

Pushes to `master` affecting the app publish the configured version, `latest`,
and a `sha-<commit>` tag. Pull requests build all five architectures without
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
and all five architectures. Only the Home Assistant variant receives `BUILD_VERSION`
and runs as root for its `/data` mount. Each variant has its own build cache.
Compose continues to build locally by default and does not depend on GHCR.

## Kaliumsoft Home Assistant theme

The optional theme is in [`themes/kaliumsoft.yaml`](themes/kaliumsoft.yaml).
To install it, copy that file into the Home Assistant `themes` directory, then
add `frontend: themes: !include_dir_merge_named themes` to `configuration.yaml`
(or merge the theme folder into your existing theme include). Restart Home
Assistant, open your profile, and select **Kaliumsoft** under Theme. It follows
the system's light or dark appearance.
