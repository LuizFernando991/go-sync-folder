# Sync Drive Server On Ubuntu VPS Or EC2

Guide to install, update, test, and uninstall the central Sync Drive server on Ubuntu.

Defaults used by the local installer:

- Service: `syncdrive-server`
- Binary: `/opt/syncdrive/syncdrive-server`
- Data directory: `/var/lib/syncdrive`
- Listen address: `:8080`
- Service user: `syncdrive`

Replace `SERVER_IP` and `change-this-token` with your own values.

## Automatic Install Inside The Server

If you are already inside the VPS/EC2 and have the project source code:

```bash
sudo SYNC_DRIVE_TOKEN="change-this-token" ./scripts/install-server-local.sh
```

If you already have a compiled binary inside the server:

```bash
sudo SYNC_DRIVE_TOKEN="change-this-token" \
  BIN_SOURCE=/path/to/syncdrive-server \
  ./scripts/install-server-local.sh
```

Change port or data directory:

```bash
sudo SYNC_DRIVE_TOKEN="change-this-token" \
  LISTEN_ADDR=":9090" \
  DATA_DIR="/data/syncdrive" \
  ./scripts/install-server-local.sh
```

Uninstall:

```bash
sudo ./scripts/uninstall-server-local.sh
```

Uninstall and delete server data:

```bash
sudo DELETE_DATA=true ./scripts/uninstall-server-local.sh
```

## Manual Install From Your PC

Build a Linux `amd64` binary:

```bash
GOOS=linux GOARCH=amd64 go build -buildvcs=false -o syncdrive-server-linux ./cmd/syncdrive-server
```

Send it to the server:

```bash
scp syncdrive-server-linux root@SERVER_IP:/root/syncdrive-server
```

Enter the server:

```bash
ssh root@SERVER_IP
```

Prepare files:

```bash
chmod +x /root/syncdrive-server
mkdir -p /root/syncdrive-data
```

Manual smoke test:

```bash
SYNC_DRIVE_TOKEN="change-this-token" \
/root/syncdrive-server -addr :8080 -data /root/syncdrive-data
```

From another terminal on your PC:

```bash
curl http://SERVER_IP:8080/healthz
```

Expected response:

```text
ok
```

## Run In The Background With systemd

Create the service:

```bash
nano /etc/systemd/system/syncdrive-server.service
```

Content:

```ini
[Unit]
Description=Sync Drive Server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
Environment=SYNC_DRIVE_TOKEN=change-this-token
ExecStart=/root/syncdrive-server -addr :8080 -data /root/syncdrive-data
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
```

Enable and start:

```bash
systemctl daemon-reload
systemctl enable --now syncdrive-server
systemctl status syncdrive-server
```

Logs:

```bash
journalctl -u syncdrive-server -f
```

If using `ufw`, allow the port:

```bash
ufw allow 8080/tcp
ufw status
```

On AWS EC2, also allow TCP port `8080` in the instance Security Group.

## Smoke Test The API

You can exercise the server directly with `curl` (no client needed). All `/v1/*`
endpoints require the bearer token.

Upload a file (`mtime` is RFC3339):

```bash
curl -X PUT \
  "http://SERVER_IP:8080/v1/files/test-vps/test.txt?mtime=2026-01-01T00:00:00Z" \
  -H "Authorization: Bearer change-this-token" \
  --data-binary "server test"
```

List the manifest (files and directories):

```bash
curl "http://SERVER_IP:8080/v1/manifest" \
  -H "Authorization: Bearer change-this-token"
```

Download it back:

```bash
curl "http://SERVER_IP:8080/v1/files/test-vps/test.txt" \
  -H "Authorization: Bearer change-this-token"
```

Expected output:

```text
server test
```

To set up real folder synchronization on a PC, install the daemon — see
[README-CLIENT.md](README-CLIENT.md).

## Update The Server

From your PC:

```bash
GOOS=linux GOARCH=amd64 go build -buildvcs=false -o syncdrive-server-linux ./cmd/syncdrive-server
rsync --partial --inplace --progress syncdrive-server-linux root@SERVER_IP:/root/syncdrive-server
ssh root@SERVER_IP "systemctl restart syncdrive-server"
```

Recent logs:

```bash
ssh root@SERVER_IP "journalctl -u syncdrive-server -n 80 --no-pager"
```

## Uninstall

On the server:

```bash
systemctl disable --now syncdrive-server
rm -f /etc/systemd/system/syncdrive-server.service
systemctl daemon-reload
rm -f /root/syncdrive-server
```

Synced files are stored in:

```text
/root/syncdrive-data
```

Delete the data too:

```bash
rm -rf /root/syncdrive-data
```

## HTTPS Note

For real internet use, put HTTPS in front of the server with Caddy, Nginx, or another reverse proxy.

With HTTPS, make the server listen locally:

```ini
ExecStart=/root/syncdrive-server -addr 127.0.0.1:8080 -data /root/syncdrive-data
```

Then point clients to:

```text
https://your-domain.com
```

