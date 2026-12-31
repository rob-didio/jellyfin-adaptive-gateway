# Jellyfin Adaptive Gateway

Keep watching in Infuse when your mobile connection slows down. Choose a transcoding preset as a ceiling. The gateway can reduce the video bitrate as delivery falls behind, then try a higher rate when conditions improve. Jellyfin still handles accounts, watch progress and transcoding.

**[Install and connect your first device](INSTALL.md)** · [Settings](#settings) · [Troubleshooting](INSTALL.md#troubleshooting) · [Building from source](#building-from-source)

## Is this for me?

Use it if your media plays well at home but a fixed quality setting on the road gives you stalls or a needlessly soft picture. You need a working Jellyfin server that can transcode your content in real time.

- **On the go**, connect one device to the gateway. In Infuse, select an explicit transcode quality such as **1080p / 20 Mbps**. The gateway can start below that ceiling and move up or down.
- **At home**, keep your original Jellyfin address for direct playback, HDR and original audio. Normal direct-file requests and downloads also pass through the gateway unchanged.
- **For administrators**, the optional plugin adds settings and a live status page to Jellyfin. The gateway works without it. Installing the plugin alone leaves your playback route unchanged.

```text
Phone on private network  -->  Adaptive Gateway  -->  Jellyfin  -->  FFmpeg
Home player               ------------------------>  Jellyfin
```

## Quick start

1. Choose the **Windows x64 ZIP** or **Linux x64 tarball** from a release build. Extract it on the server into a writable, private folder. Use the [Docker instructions](INSTALL.md#docker-compose) for Compose.
2. Double-click **Start Gateway.cmd** on Windows or run `./start.sh` in the extracted Linux folder. No Go, Python, .NET SDK or Jellyfin API key is needed for the native gateway packages.
3. Accept the default Jellyfin URL if it runs locally on port 8096. Choose **this computer only** for a local test or **Tailscale** for a phone on your private network. Leave the gateway port at 18098 if it is free.
4. Keep the terminal open. Use the displayed gateway address in your client and sign in with your existing Jellyfin account. [Verify playback and roll back](INSTALL.md#verify-playback) before changing more devices.

The first run checks the port, state folder, policy and Jellyfin connection. Subsequent launches use `gateway.json` in the extracted folder. The launcher stays in the foreground and makes no service, firewall or routing changes.

**Keep the listener private.** It serves the full Jellyfin API over HTTP. Use an encrypted VPN or a trusted HTTPS reverse proxy. Never forward the gateway port directly from the internet.

## What the gateway adapts

The current focus is Infuse with Jellyfin 12.4 and on-demand HLS using H.264, three-second MPEG-TS segments, a play session ID and a video ceiling of 2–50 Mbps. Matching master requests can force audio and video transcoding and limit dimensions to 1080p. Live TV, fMP4, HEVC-only streams and base-path deployments are outside the target.

The gateway times consecutive segment requests and checks encoder delay and server load. A fast refill can justify a higher bitrate. Once the player is requesting segments at playback speed, the gateway can try one higher step after at least 65 seconds of **estimated** lead and 45 seconds of steady playback, subject to other load and timing checks. It backs off if delivery deteriorates. Resolution changes are reserved for seeks or restarts. An encoder restart can still cause a stall.

The controller estimates lead from playback reports and segment timing. It cannot read Infuse's actual buffer. Each session has independent state. Recent delivery history can carry over in memory for the same device and token for up to ten minutes.

## Settings

Defaults work without a policy file. To customize behavior, copy [examples/policy.json](examples/policy.json) to `state/policy.json` or use the [optional dashboard](INSTALL.md#optional-dashboard). Start a new play session after making a change.

| Setting | Default | Effect |
| --- | --- | --- |
| `enabled` | true | Set to false to pass new streams through unchanged. |
| `coldKbps` | 2500 | Starting video limit before enough measurements exist. Choose 1250, 2500 or 3500. |
| `probe` | true | Permit trials based on estimated lead. Measured refill upgrades work independently. |
| `clients` | [] | Match client names, for example `["Infuse"]`. |
| `devices` | [] | Match Jellyfin device IDs. |
| `users` | [] | Match Jellyfin user IDs with or without dashes. The gateway verifies the user through `/Users/Me`. |

An empty list matches everyone. Each filled list must match, ignoring case. Missing required identity, a failed lookup, invalid JSON or unknown policy keys cause new streams to pass through. These filters select playback behavior. Always use Jellyfin's access controls for authorization.

## Privacy

The gateway processes authenticated requests. It needs no separate user database or saved Jellyfin password. Local settings may identify your network, users and devices. Keep them private. The gateway writes a status snapshot every four seconds with anonymous stream numbers, rates, estimated lead, CPU and pause/trial flags. The snapshot omits account names, titles, tokens and device IDs.

When reporting a problem, include versions, operating system, selected preset and what happened. Remove hostnames, addresses, paths and account details. Never attach unedited request URLs, headers, raw proxy logs, state folders or credentials.

## Building from source

Use Go 1.25 or newer. Run these commands in the project root.

```sh
go test -count=1 ./...
go vet ./...
go build -trimpath -o gateway .
```

On Windows, use `-o gateway.exe`. Run the resulting executable with `-setup`, then with `-config gateway.json`. See [manual operation](INSTALL.md#manual-operation) for flags.

For Windows and Linux x64 archives and SHA-256 checksums in `dist/0.1.1/`, run `python scripts/package.py` with Python 3.10+. Add `--plugin` to build the Jellyfin 12.4 dashboard with .NET 10 and NuGet. Builds are unsigned. The script does not publish files.

## License

Jellyfin Adaptive Gateway, including the optional dashboard plugin, is licensed under the [GNU General Public License, version 3 only](LICENSE) (`GPL-3.0-only`). This license also applies to the project's v0.1.1 release. Third-party components retain their own licenses.
