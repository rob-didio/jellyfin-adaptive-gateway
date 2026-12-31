# Install Adaptive Gateway

[Get the beta from GitHub Releases](https://github.com/rob-didio/jellyfin-adaptive-gateway/releases). Select a release marked **Pre-release** for beta testing. Older v0.1.1 files use the previous project name.

Start with one device. Keep the original Jellyfin address so you can switch back at any time. The gateway runs alongside Jellyfin. You can leave Jellyfin running throughout the basic installation.

## Before you start

- Confirm the device already plays a video in Jellyfin and the account can transcode. Use a high-bitrate video for the adaptive test.
- Choose a free port, typically **18098**. Leave Jellyfin on its existing port, typically **8096**.
- For a phone away from home, connect the server and phone to the same private VPN. The guided setup can detect an active Tailscale IPv4 interface. It does not configure Tailscale, access rules or your firewall.
- Use an x64 Windows or Linux host for the prebuilt gateway. Use the source tree for [Docker Compose](#docker-compose). The optional dashboard targets Jellyfin 12.4.

### Verify a download

Compare the archive's SHA-256 digest with its entry in `SHA256SUMS` before extracting. On Windows, use `Get-FileHash .\adaptive-gateway-0.2.0-beta.1-windows-amd64.zip -Algorithm SHA256` in PowerShell. On Linux, use `sha256sum adaptive-gateway-0.2.0-beta.1-linux-amd64.tar.gz`. If the values differ, stop and get a fresh copy. These checks detect a changed download. The builds are unsigned.

## Windows

1. Get the release file ending in `windows-amd64.zip`. Choose **Extract All** and pick a writable folder outside your web root, media folders and any public or synced share. Do not run the launcher inside the ZIP.
2. Open the extracted folder and double-click **Start Gateway.cmd**. The launcher runs setup on first use.
3. Follow [the three prompts](#first-run). Keep the window open while streaming. Start it again with the same launcher after a reboot.

## Linux

Extract the release tarball into a private directory as an ordinary user. For version 0.2.0-beta.1, run the following in the download folder.

```sh
tar -xzf adaptive-gateway-0.2.0-beta.1-linux-amd64.tar.gz
cd adaptive-gateway-0.2.0-beta.1-linux-amd64
./start.sh
```

Keep the terminal session open. Use the same launcher for subsequent starts. No root privileges are needed for the default port.

## First run

| Prompt | What to enter |
| --- | --- |
| Jellyfin server URL | Press Enter for `http://127.0.0.1:8096` if Jellyfin is on this machine. Otherwise enter its reachable HTTP or HTTPS origin. Omit usernames, passwords, tokens, paths and query strings. |
| Access | **1** keeps the listener local. **2** binds only to the detected Tailscale address. Select 2 for a phone using Tailscale. Without a detected interface, setup uses local access and skips this prompt. |
| Gateway port | Press Enter for 18098, or enter a different unused port. |

Look for **Checks passed**, followed by **listening**. Setup saves `gateway.json` in the extracted folder. The launcher starts the gateway and prints its URL. The `state` directory holds playback settings and status. Keep this directory private and use a separate one per gateway.

To change settings, stop the gateway with Ctrl+C when nobody is watching. Open a terminal in the extracted folder. Run `.\gateway.exe -setup` on Windows or `./gateway -setup` on Linux, then start the launcher again. Failed checks leave your previous settings intact.

The example below shows local access. Choose option 2 for direct Tailscale access. The port shown is an example.

![Guided setup example](docs/setup.png)

## Connect Infuse

1. On the intended device, open the displayed gateway URL followed by `/System/Info/Public` in a browser. Check that the response identifies your Jellyfin server. A local-only test uses `http://127.0.0.1:18098/System/Info/Public` on the server itself. On a phone, 127.0.0.1 points back to the phone.
2. In Infuse, add the gateway as a Jellyfin server address or an alternate endpoint for your existing server. If the app separates fields, use the displayed **host** without `http://`, the displayed **port**, and HTTPS off for a direct Tailscale connection. For a trusted HTTPS reverse proxy, use its hostname, HTTPS port and HTTPS on.
3. Use the same Jellyfin account for shared history. Leave other players on the original address. For a cellular test, turn off Wi-Fi, keep Tailscale connected and confirm Infuse is using the gateway endpoint.

**Protect access.** The listener accepts plain HTTP and exposes the Jellyfin API to anyone who can reach it. Use a private encrypted tunnel or trusted HTTPS reverse proxy. Restrict clients with VPN and firewall rules. Never open a router port to this service. Avoid HTTP over untrusted networks, including the connection from the gateway to Jellyfin.

## Verify playback

1. Play an original-quality file. Direct file delivery should work as usual and may produce no adaptive status entry.
2. Choose an explicit transcode preset in Infuse, for example **1080p / 20 Mbps**, and start a new stream. Normal Play may keep using the original file.
3. Look for `stream ceiling=` and `starting=` in the console or a stream in `state/status.json`. A starting value of `2500000` means 2.5 Mbps of video. Infuse can continue to show the selected ceiling.
4. Let it run for several minutes. Watch for stalls and audio sync. Try a seek, stop and resume. Check watch progress. A stable bitrate is normal when a higher step would be unsafe.

**Rollback** — Switch the client back to the original Jellyfin address before pressing Ctrl+C. Stopping the gateway interrupts its active streams. To disable adaptation for new sessions while keeping the proxy online, set `"enabled": false` in `state/policy.json`. A missing file enables the defaults.

## Docker Compose

Use the source folder containing `compose.yaml` and `Dockerfile`. The standalone Compose service builds locally, runs as UID/GID 1000, publishes only on host loopback, keeps state in a named volume and restarts unless stopped.

```sh
docker compose config --quiet
docker compose up -d --build
docker compose logs --tail 20 gateway
```

Open `http://127.0.0.1:18098/System/Info/Public` on the host. The default upstream is `http://host.docker.internal:8096`. The container must be able to reach it. A server listening only on host loopback may be unreachable. In that case try the native package on the host.

Set alternate values in a local `.env` beside `compose.yaml`, then run `docker compose up -d` again. This example uses a different port and assumes the Jellyfin service is **already on the same Docker network**.

```dotenv
JAG_PORT=18099
JAG_UPSTREAM=http://jellyfin:8096
```

For an existing Jellyfin Compose stack, add the gateway service and named volume to that project, change its build context to this source directory, and use the actual Jellyfin service name as the upstream host. Share a network between the services. For remote access, put a trusted HTTPS reverse proxy in front of the gateway or use the native Tailscale option. The standalone Docker service does not bind to your VPN address.

In the standalone project, run `docker compose down` to stop and remove the container while retaining the volume. In a shared stack use `docker compose stop gateway` to avoid stopping Jellyfin.

## Optional dashboard

![Dashboard showing sample playback data](docs/dashboard.png)

The plugin is a separate download ending in `plugin-jellyfin-12.4.zip`. Install it only after the gateway works. Both processes must be able to read and write the same private directory.

1. Note the absolute path printed as **Private state directory**. Stop Jellyfin during a maintenance window.
2. Extract the plugin ZIP into Jellyfin's plugins directory. Check the resulting path is `plugins/AdaptiveGateway/Jellyfin.Plugin.AdaptiveGateway.dll`. Jellyfin must be able to write metadata in that folder.
3. Set `JAG_STATE_DIR` in the environment of the **Jellyfin process** to the absolute state path. A variable set in a terminal affects only programs started from that environment. Supply it to the actual service or launcher.
4. Start Jellyfin. As an administrator, open the Adaptive Gateway plugin settings. Check the heartbeat and save your preferred settings. Changes apply to new play sessions.
5. To uninstall, stop Jellyfin, remove the plugin folder and environment variable and start Jellyfin again. The gateway retains the saved policy.

For Docker, mount the same `gateway-state:/state` volume in Jellyfin and set `JAG_STATE_DIR=/state` there. Use matching service user IDs. The gateway accepts `JAG_UID` and `JAG_GID` overrides in Compose. Give that user ownership of the volume before changing IDs.

## Manual operation

Run these from the extracted directory. On Windows substitute `.\gateway.exe` for `./gateway`. The check needs the listening port to be free and exits after verification.

```sh
./gateway -check -config gateway.json
./gateway -config gateway.json
```

Alternatively, skip the launcher and choose settings for one invocation. Running the executable without `-config` uses its defaults or explicit flags. Do not combine `-config` with `-listen` or `-upstream`.

```sh
./gateway -listen 127.0.0.1:18099 -upstream http://127.0.0.1:8096 -state ./test-state
```

For a reverse proxy, support WebSockets, avoid buffering HLS responses and verify remote access rules. Set Jellyfin's Known Proxies to trust only the gateway's actual address when needed. For one trusted HTTP proxy, use `-trusted-proxy IP` only when it overwrites both `X-Real-IP` and `X-Forwarded-Proto`. Use `-tailscale-proxy` only on 127.0.0.1 behind a TCP forwarder delivering PROXY v1 with a Tailscale client address. These modes are mutually exclusive. Direct Tailscale binding needs neither.

The optional Windows helper requires Python 3. Run `python scripts/nzbget_windows.py --state ".\state" --nzbget "C:\path\to\NZBGet"` as the NZBGet user. It attempts to reduce unpack helper I/O priority during adaptive playback and restore it on idle or Ctrl+C. Abrupt termination may leave already-running helpers at low priority until they exit.

## Troubleshooting

| Symptom | What to check |
| --- | --- |
| Cannot listen | Stop a duplicate instance or pick a free port. If using a VPN, confirm it is connected and its address has not changed. |
| Jellyfin cannot be reached or HTTP 502 | Test the upstream URL from the gateway host or container. Check the port, scheme, certificate and firewall. Use the root server URL without redirects. |
| Docker returns HTTP 503 | If Jellyfin works directly, check its logs for a blocked address. The host may see the Docker network as a remote client. Use a native install or a shared private Docker network and verify the proxy configuration. Keep IP filtering enabled. |
| Local test works but phone cannot connect | Rerun setup with Tailscale connected and select option 2, or configure your private proxy. Verify VPN access rules and the exact address and port. |
| No adaptive streams | Check the client is using the gateway, the account can transcode and an H.264 HLS preset is selected. Check `policyValid` and `enabled` in the status file. |
| No dashboard heartbeat | Check the shared state path, file permissions, service environment, system clock and that the gateway is running. |
| Setup cannot save files | Move the extracted folder to a private location writable by your user. Avoid running as administrator to work around permissions. |

## Updating

Extract the new version alongside the old one. Stop the previous instance once playback ends. Copy only your trusted `gateway.json` and `state/policy.json` if present, or keep using the same external state directory. Run the check and restart. Keep the previous folder until you have verified playback. Never upload your configured installation folder.
