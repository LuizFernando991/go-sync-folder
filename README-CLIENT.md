# Sync Drive Client On Linux

Guide to install, configure, test, update, and uninstall the Sync Drive client on a Linux PC.

The client is `syncdrive-daemon`: a background service that watches one or more
folders and exposes a local web dashboard for configuration. It is the only client —
there is no separate command-line sync binary.

## Install The Daemon

From the project directory:

```bash
chmod +x scripts/install-linux.sh scripts/uninstall-linux.sh
./scripts/install-linux.sh
```

The script:

- builds `syncdrive-daemon` and installs it into `~/.local/bin`;
- creates a `systemd --user` service;
- starts the daemon in the background.

Local dashboard:

```text
http://127.0.0.1:57420
```

To use a custom port:

```bash
SYNCDRIVE_PORT=8888 ./scripts/install-linux.sh
```

## Configure From The Dashboard

Open:

```text
http://127.0.0.1:57420
```

Fill in:

```text
Server: http://SERVER_IP:8080
Token: your-token
Sync interval: 30s
File debounce: 800ms
```

For quick testing, you can use:

```text
Sync interval: 1s
```

Then add a folder.

Example:

```text
Name: My Files
Local folder: /home/luiz/SyncDrive
Remote folder: my-files
Mode: Two-way
Active: Yes
```

Click `Save changes`.

## Sync Modes

- `Two-way`: local changes upload and remote changes download.
- `Push only`: local changes upload to the server.
- `Pull only`: server changes download without uploading local files.

## How Remote Folder Works

`Remote folder` is the namespace on the server.

Example:

PC 1:

```text
Local folder: /home/luiz/Projects
Remote folder: projects
```

PC 2:

```text
Local folder: /home/maria/Projects
Remote folder: projects
```

Both computers sync with the same server path:

```text
syncdrive-data/files/projects
```

## Test

Create the configured local folder:

```bash
mkdir -p /home/luiz/SyncDrive
```

Create a file:

```bash
echo "sync drive test" > /home/luiz/SyncDrive/test.txt
```

Watch logs:

```bash
journalctl --user -u syncdrive.service -f
```

You should see something like:

```text
upload test.txt
```

To test download, configure another PC or another local folder using the same `Remote folder`.

## Useful Commands

Status:

```bash
systemctl --user status syncdrive.service
```

Restart:

```bash
systemctl --user restart syncdrive.service
```

Stop:

```bash
systemctl --user stop syncdrive.service
```

Start:

```bash
systemctl --user start syncdrive.service
```

Logs:

```bash
journalctl --user -u syncdrive.service -f
```

## Config File

The daemon uses:

```text
~/.config/syncdrive/config.json
```

Example:

```json
{
  "server_url": "http://SERVER_IP:8080",
  "token": "your-token",
  "interval": "30s",
  "debounce": "800ms",
  "folders": [
    {
      "name": "My Files",
      "local_path": "/home/luiz/SyncDrive",
      "remote_path": "my-files",
      "mode": "two_way",
      "enabled": true
    }
  ]
}
```

The dashboard listen address is set via the `SYNCDRIVE_ADMIN_ADDR` environment variable (default `127.0.0.1:57420`) and is not stored in the config file. Use `SYNCDRIVE_PORT` in the install script to change only the port.

JSON mode values:

```text
two_way
push
pull
```

## Run Without Installing

For testing without a service:

```bash
go run ./cmd/syncdrive-daemon -config /tmp/syncdrive-config.json
```

Open:

```text
http://127.0.0.1:57420
```

## Update The Client

From the project directory:

```bash
./scripts/install-linux.sh
systemctl --user restart syncdrive.service
```

## Uninstall

Remove the user service:

```bash
./scripts/uninstall-linux.sh
```

This removes the `systemd --user` service but keeps the config:

```text
~/.config/syncdrive
```

To remove config and the binary too:

```bash
rm -rf ~/.config/syncdrive
rm -f ~/.local/bin/syncdrive-daemon
```

## Notes

- The local watcher uploads changes almost immediately.
- The `interval` polls the server manifest to discover changes made on other PCs. Changes to the interval in the dashboard take effect immediately without restarting the daemon.
- The client does not download everything on each interval; it compares metadata and downloads only changed files.
- Whole directory trees are mirrored, including empty folders. Deleting a folder on one machine removes it on the others; creating an empty folder propagates it too.
- Uploads and downloads use streaming without loading whole files into memory.
- While a file is downloading, a `<filename>.downloading` placeholder appears in the folder. It is removed automatically when the download finishes, fails, or the daemon restarts.
- If there is a conflict, the file with the newest modification time wins.

