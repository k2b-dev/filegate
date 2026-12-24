# Filegate

Filegate exposes **one Linux directory over HTTP**. A trusted backend can list
files, stream byte ranges, manage entries and provision directories with Unix
ownership and POSIX ACLs. The same directory can also be exported over NFS.
Each request reads the live filesystem.

**Upgrading from v7?** Stop the service and follow the
[migration guide](docs-site/docs/en/upgrade.md) before running the package
manager. Filegate v8 requires a new configuration and matching clients.
Back up the v7 data, private state and directory permissions first.

## Try it on Linux

[Install a Linux package](#install-a-linux-package) or run `make build` from
the checkout. Create the data directory and a private token file outside it.
Save this read-only configuration as `conf.yaml`.

```yaml
root: /srv/filegate/cloud
read_only: true
auth:
  token_file: /etc/filegate/token
```

Run `filegate serve --config conf.yaml` (or `bin/filegate serve --config conf.yaml`
for a source build). See [the first run](docs-site/docs/en/getting-started.md)
for a disposable example. The default listener is `127.0.0.1:8080`.
Read-only access requires no database or private directory. Writes require
a service-owned staging directory on the same mount, outside the visible tree.

Your application owns authorization. It can issue short-lived signed links
for direct GET, HEAD and PUT. Optional tus 1.0 uploads resume across restarts
and stay private until an authorized backend commits them. External changes
can replace a path at any time. Filegate provides no cross-writer locks,
stable file IDs, snapshots or index.

- [Configuration](docs-site/docs/en/configuration.md) and [security](docs-site/docs/en/security.md)
- [HTTP API](docs-site/docs/en/http-api.md) and [permissions](docs-site/docs/en/permissions.md)
- [TypeScript](docs-site/docs/en/ts-sdk.md) and [Go](docs-site/docs/en/go-sdk.md)
- [Development and tests](docs-site/docs/en/development/architecture.md)

## Install a Linux package

The commands below install **v8.0.0**.
For ARM64 systems, replace `amd64` with `arm64` in both the URL and filename.

### Debian

```sh
curl -fLO https://github.com/k2b-dev/filegate/releases/download/v8.0.0/filegate_linux_amd64.deb &&
  sudo apt install ./filegate_linux_amd64.deb
```

### Rocky Linux

```sh
curl -fLO https://github.com/k2b-dev/filegate/releases/download/v8.0.0/filegate_linux_amd64.rpm &&
  sudo dnf install ./filegate_linux_amd64.rpm
```

The packages include the CLI, a systemd unit and a read-only configuration.
[Configure the service](docs-site/docs/en/operations.md) before enabling it.
