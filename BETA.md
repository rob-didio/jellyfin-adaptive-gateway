# Try Adaptive Gateway in five minutes

Start with [the install guide](INSTALL.md). Use one device, a private VPN or trusted HTTPS proxy, and your own media. Keep your usual Jellyfin address handy. You don't need the dashboard, the unpack helper or a second library.

## Run one comparison

1. **Baseline.** Pick a high-bitrate video that your server can transcode. Play a familiar scene through your usual server address. Note the quality setting, seconds until the picture appears and any stalls.
2. **Direct playback.** Connect through the gateway using the same account. Choose Original. Confirm playback, audio and watch progress still work. An empty dashboard is expected for direct play.
3. **Adaptive playback.** Start a new stream of the same scene using an explicit transcode preset in Infuse, such as 1080p / 20 Mbps. Leave Wi-Fi off if testing on cellular. Check your mobile data allowance first.
4. **Watch for five minutes.** Note startup time, freezes, audio sync and bitrate changes. The player can keep displaying the ceiling. Look for a stream in `state/status.json` or the dashboard. A steady rate can be the right choice. A missing lead estimate does not mean an empty buffer.
5. **Seek and resume.** Skip ahead, pause, resume, then stop. Check the resume point in Jellyfin. Switch back to your usual server address before stopping the gateway with Ctrl+C.

Stop early and switch back if playback is worse. If the video never starts, note whether the dashboard incorrectly shows a new stream.

## Tell us how it went

[Send a beta report or report a bug](https://github.com/rob-didio/jellyfin-adaptive-gateway/issues/new/choose). Successful runs and abandoned installs are both useful. Include the step where you got stuck, your platform, preset and approximate timings. Try another setup only if you want to.

**Reports are public.** Never paste full logs, stream URLs, headers, account details, IP addresses, device IDs, private paths or configuration files. Omit media names and use rounded timings. For a potential security issue, use GitHub's private vulnerability reporting option if available. Keep sensitive details out of public issues.
