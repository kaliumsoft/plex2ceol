# plex2ceol

Play your Plex music library on a Denon CEOL.

Open the web page on a phone or computer, pick an album and press play. The
CEOL plays the music. The browser is only the remote control. The app runs in
Docker on any machine in your LAN.

Playback is reported to Plex under the account of `PLEX_TOKEN`, as the device
"Denon CEOL", so it shows in the Plex dashboard and play history.

You can browse albums, artists, Plex playlists and genres. A whole artist or
album can be played or added to the queue at once. Artists, albums, playlists and
genres can be played shuffled. Shuffle on the Queue page mixes the tracks that are
still to come, and Move on each entry puts it first, last or one step up or down.

On the Queue page, Play next moves an entry immediately after the current track.
Drag tracks above or below another entry to reorder them, or use the Move buttons.
Choose **Save as Plex playlist** and enter a name to save the current queue in
order under the account that owns `PLEX_TOKEN`. Save before playback to keep
the full list.

Each track leaves the queue when it finishes. Skipped tracks stay in the queue.
Repeat queue keeps all entries and loops back to the first track after the last
finishes. Repeat defaults to off after an app restart.

The queue and the play history are kept, so they are still there after a restart.

Audio downloads read ahead into an 8 MiB queue in memory per active stream,
starting delivery after the first 1 MiB (or the end of a shorter track).
Interrupted direct-play downloads resume from the last received byte, with up to
three resume attempts. Plex must return the exact requested byte range.
Transcoded downloads are buffered too, but cannot be resumed safely by byte range.

Docker Compose is the primary installation method. An optional
[Home Assistant app](DOCS.md) is available for Home Assistant OS / Hass.io.

Prebuilt nonroot images for x86_64, ARM64, ARMv6, ARMv7 and 32-bit x86 are published at
`ghcr.io/kaliumsoft/plex2ceol`, with `latest`, version, and `sha-<commit>` tags.
The optional Home Assistant image uses the separate `plex2ceol-homeassistant` name.

## Quick start

You need Docker with Compose, a Plex Media Server and a CEOL on the same network.

```sh
cp .env.example .env
# edit .env: set PLEX_URL and PLEX_TOKEN
docker compose up -d --build
```

Then open `http://<docker-machine>:6060`.

## Settings

Set these in `.env`.

| Variable | Default | Meaning |
|---|---|---|
| `PLEX_URL` | required | Address of the Plex server, such as `http://192.168.1.10:32400`. |
| `PLEX_TOKEN` | required | Your Plex token. |
| `CEOL_HOST` | empty | IP or host name of the CEOL, with an optional `:port` (default 60006). Empty means: search the network. |
| `PUBLIC_URL` | empty | Address at which the CEOL reaches this app. Empty means: worked out from the network route to the CEOL. |
| `LISTEN` | `:6060` | Address the app listens on. |
| `DB_PATH` | `plex2ceol.db` | Database with the queue and the history. The Docker image sets `/data/plex2ceol.db`: leave it unset there. |

## Your data

The queue and the play history are in the Docker volume `plex2ceol_data` (the
name starts with the folder name). They survive restarts and updates. `docker
compose down -v` deletes them.

To back up or move it, stop the app with `docker compose stop`. The first command
saves the volume to a file. The second restores it, for example on another
machine after `docker compose create`.

```sh
docker run --rm -v plex2ceol_data:/data -v "$PWD":/backup alpine tar czf /backup/plex2ceol-data.tar.gz -C /data .
docker run --rm -v plex2ceol_data:/data -v "$PWD":/backup alpine tar xzf /backup/plex2ceol-data.tar.gz -C /data
```

## Network modes

**Host network (default).** The container uses the network of the Docker
machine. The app can find the CEOL by itself (UPnP), and `CEOL_HOST` and
`PUBLIC_URL` can stay empty. This needs Docker on Linux.

**Bridge network.** UPnP discovery does not cross a Docker bridge. So you must
set `CEOL_HOST` and `PUBLIC_URL`, and publish the port. `docker-compose.yml`
has the lines, commented out. The app also needs outbound TCP 23 to the CEOL.
It uses it to set the volume while the CEOL is on another input.

## Find your Plex token

Follow the Plex support article
[Finding an authentication token](https://support.plex.tv/articles/204059436-finding-an-authentication-token-x-plex-token/).
The token gives access to your server. Keep `.env` private.

## Formats

- Sent to the CEOL as they are: FLAC, MP3, AAC and WAV.
- Everything else, ALAC included, is converted by Plex to MP3 320. So are files
  with more than two channels. You cannot seek in a converted track. The track
  list marks them as "Converted".

## Troubleshooting

**The CEOL is not found.**

- Turn the CEOL on and check that it is connected to the network.
- Set `CEOL_HOST` to its IP address. A fixed address in your router helps.
- With a bridge network, `CEOL_HOST` is required.
- The name in `CEOL_HOST` is resolved inside the container. `.local` (mDNS)
  names do not resolve there. Use the IP address or a name from your DNS server.

**The CEOL is found but stays silent.**

- The CEOL fetches the music from this app. It must reach `PUBLIC_URL`, or
  port 6060 (the port in `LISTEN`) of the Docker machine.
- Check the firewall of the Docker machine.
- With a bridge network, check that `PUBLIC_URL` is the address of the Docker
  machine, not of the container.

**The volume does not change while the CEOL is on another input.**

- The app then sets the volume over TCP port 23 of the CEOL. Check that no
  firewall blocks outbound TCP 23 from the Docker machine to the CEOL.

**The app stops with "DB_PATH: cannot use the database".**

- The app runs as user 65532 and must be able to write to the folder of the
  database. The named volume in `docker-compose.yml` is set up for that.
- If you mount a folder of the host instead, give it to that user:
  `sudo chown -R 65532:65532 <folder>`.

**Logs:** `docker compose logs -f`

## Limits

- There is no login. Anyone who can open the page controls the CEOL. Keep it on
  your LAN and do not expose it to the internet.
- There is a short gap between tracks.
- Playback does not resume by itself after a restart. The queue comes back
  stopped, and play starts the current track from the beginning.
- One play or "Add to queue" of an artist, playlist or genre loads at most 1000
  tracks.
- Jellyfin is not supported yet.

## License

plex2ceol is licensed under the [GNU AGPL v3.0](LICENSE). If you run a modified
version as a network service, you must offer its source to its users.
