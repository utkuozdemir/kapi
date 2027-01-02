# Installation

| Platform | Ways to install |
|---|---|
| [macOS](#macos) | [Homebrew](#homebrew), [binary](#binary), [start at boot](#start-at-boot) |
| [Linux](#linux) | [deb or rpm package](#deb-and-rpm-packages), [binary](#binary-1) |
| [Docker](#docker) | [container image](#docker), [docker compose](#docker-compose) |
| [Kubernetes](#kubernetes) | [Helm chart](#kubernetes) |
| [Windows](#windows) | [binary](#windows) |

You can start `kapi` without a config, and add your AI server and users in the admin UI. `kapi` saves them in `state.yaml` in the current folder, `--state-file` sets another path. To use a config file instead, start with [examples/minimal.yaml](../examples/minimal.yaml) and set the keys in it. All settings are in [CONFIGURE.md](CONFIGURE.md).

To look around without a config, run `kapi --demo`.

`kapi` opens two ports:

- `8080` for the tools of your users. They need an API key.
- `9090` for the admin UI. It has no login, so do not expose it. See [SECURITY_MODEL.md](SECURITY_MODEL.md).

Replace `X.Y.Z` below with a version from the [releases page](https://github.com/utkuozdemir/kapi/releases).

## Install the web UI as an app

Open the admin UI in Chrome, Edge, or another browser which supports web app installation. Use the install icon in the address bar to open kapi in its own window with its app icon. The member portal can be installed the same way.

Browsers require HTTPS except on `localhost` or `127.0.0.1`. The installed UI still needs the kapi listener for its live data.

## macOS

If your AI server runs on a Mac, run `kapi` on the same Mac. It uses little memory and CPU.

### Homebrew

```sh
brew install --cask utkuozdemir/tap/kapi
```

### Binary

```sh
VERSION=X.Y.Z
curl -LO "https://github.com/utkuozdemir/kapi/releases/download/v${VERSION}/kapi_${VERSION}_darwin_arm64.tar.gz"
tar xzf "kapi_${VERSION}_darwin_arm64.tar.gz"
sudo mkdir -p /usr/local/bin
sudo mv kapi /usr/local/bin/
```

Use `darwin_amd64` on a Mac with an Intel processor.

The binary is not signed by Apple. When you download it with a browser instead of `curl`, macOS refuses to start it until you remove the quarantine flag: `xattr -d com.apple.quarantine /usr/local/bin/kapi`.

### Start at boot

[kapi.plist](../install/launchd/kapi.plist) starts `kapi` at boot, before anyone logs in. This suits a Mac without a screen. If FileVault is on, `kapi` starts after someone unlocks the disk.

1. Put your config with the keys into `~/.config/kapi/config.yaml`. The state and the history are stored next to it.
2. Download the file:

   ```sh
   curl -LO https://raw.githubusercontent.com/utkuozdemir/kapi/main/install/launchd/kapi.plist
   ```

3. Replace `YOUR_USER` in `kapi.plist` with your user name. If you installed `kapi` with Homebrew, also change the path of the binary to the one that `which kapi` prints.
4. Install and start it:

   ```sh
   sudo cp kapi.plist /Library/LaunchDaemons/
   sudo chown root:wheel /Library/LaunchDaemons/kapi.plist
   sudo launchctl bootstrap system /Library/LaunchDaemons/kapi.plist
   ```

The log is in `~/Library/Logs/kapi.log`. After a change of the config, restart `kapi`:

```sh
sudo launchctl kickstart -k system/kapi
```

## Linux

### deb and rpm packages

The packages install the binary, a systemd unit and an example config:

```sh
# Debian, Ubuntu and derivatives
sudo dpkg -i kapi_X.Y.Z_linux_amd64.deb

# Fedora, RHEL and derivatives
sudo dnf install ./kapi_X.Y.Z_linux_amd64.rpm
```

The service does not start until you set it up:

1. Edit `/etc/kapi/config.yaml`. The state and the history are stored in `/var/lib/kapi`.
2. Put the API keys into `/etc/kapi/kapi.env`, so that only root can read them:

   ```sh
   sudo install -m 600 /dev/null /etc/kapi/kapi.env
   sudoedit /etc/kapi/kapi.env
   ```

   The file has one variable per line. The names contain the ID of the client in upper case, for example `KAPI_CLIENTS__ALICE_LAPTOP__KEY=...`.

3. Start the service:

   ```sh
   sudo systemctl enable --now kapi
   ```

`journalctl -u kapi` shows the log.

### Binary

```sh
VERSION=X.Y.Z
curl -LO "https://github.com/utkuozdemir/kapi/releases/download/v${VERSION}/kapi_${VERSION}_linux_amd64.tar.gz"
tar xzf "kapi_${VERSION}_linux_amd64.tar.gz"
sudo mv kapi /usr/local/bin/
```

Use `linux_arm64` on ARM. The binary has no dependencies, so it also runs on Alpine.

## Docker

```sh
docker run -d --name kapi --restart unless-stopped \
  -p 8080:8080 -p 127.0.0.1:9090:9090 \
  -v "$PWD/config.yaml:/etc/kapi/config.yaml:ro" \
  -v kapi-data:/data \
  -e KAPI_STORAGE__PATH=/data/events.db \
  ghcr.io/utkuozdemir/kapi:latest \
  --config /etc/kapi/config.yaml --state-file /data/state.yaml --admin-listen :9090
```

- Inside a container, `127.0.0.1` is the container. If the AI server runs on the same machine, use `http://host.docker.internal:<port>` as the `url` of the upstream. On Linux, also add `--add-host host.docker.internal:host-gateway`.
- `--admin-listen :9090` lets Docker reach the admin UI inside the container. `-p 127.0.0.1:9090:9090` keeps it local on your machine.
- `kapi` runs as the user `65532`. If you mount a directory instead of the volume, make it writable for this user.
- On a Mac, run the [binary](#macos) instead.

### docker compose

```yaml
services:
  kapi:
    image: ghcr.io/utkuozdemir/kapi:latest
    command: ["--config", "/etc/kapi/config.yaml", "--state-file", "/data/state.yaml", "--admin-listen", ":9090"]
    environment:
      KAPI_STORAGE__PATH: /data/events.db
    restart: unless-stopped
    ports:
      - "8080:8080"
      - "127.0.0.1:9090:9090"
    volumes:
      - ./config.yaml:/etc/kapi/config.yaml:ro
      - kapi-data:/data
    extra_hosts:
      - "host.docker.internal:host-gateway"

volumes:
  kapi-data:
```

## Kubernetes

Write a `values.yaml`. [examples/helm-values.yaml](../examples/helm-values.yaml) is a complete one, and its first lines show how to create the Secret with the API keys. Then install the chart:

```sh
helm upgrade --install kapi oci://ghcr.io/utkuozdemir/charts/kapi \
  --namespace kapi --create-namespace -f values.yaml
```

The [chart README](../charts/kapi/README.md) lists all values.

## Windows

Download the `windows_amd64` or `windows_arm64` archive from the [releases page](https://github.com/utkuozdemir/kapi/releases), and extract it. Copy `config.example.yaml` to `config.yaml`, edit it, and start `kapi` in a terminal:

```powershell
.\kapi.exe --config config.yaml
```

Windows can show a warning at the first start, because the binary is not signed.

To start `kapi` at boot, put `kapi.exe` and `config.yaml` into `C:\kapi`, and run this in PowerShell as an administrator:

```powershell
icacls C:\kapi /grant 'LOCAL SERVICE:(OI)(CI)M'
Register-ScheduledTask -TaskName kapi -User 'NT AUTHORITY\LOCAL SERVICE' `
  -Action (New-ScheduledTaskAction -Execute C:\kapi\kapi.exe -Argument '--config config.yaml' -WorkingDirectory C:\kapi) `
  -Trigger (New-ScheduledTaskTrigger -AtStartup) `
  -Settings (New-ScheduledTaskSettingsSet -ExecutionTimeLimit 0 -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries)
Start-ScheduledTask kapi
```

`-ExecutionTimeLimit 0` is important, because Windows stops a task after 3 days by default.

## Checking a download

Each release has a `checksums.txt` with the SHA-256 sums of all files:

```sh
sha256sum --check --ignore-missing checksums.txt
```
