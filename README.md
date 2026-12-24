# Filegate

Filegate exposes **one Linux directory over HTTP**. A trusted backend can list
files, stream byte ranges, manage entries and provision directories with Unix
ownership and POSIX ACLs. The same directory can also be exported over NFS.
Each request reads the live filesystem.

**Development branch for v8.** The configuration and clients have changed.
Read the [manual migration guide](docs-site/docs/en/upgrade.md) before switching
an existing installation. Keep your v7 backup, including private data.

## Try it on Linux

Run `make build` from the checkout. Point `bin/filegate serve --config conf.yaml`
at a YAML file like this one. Create the directory and supply a private token
file outside it before starting.

```yaml
root: /srv/filegate/cloud
read_only: true
auth:
  token_file: /etc/filegate/token
```

Follow [the first run](docs-site/docs/en/getting-started.md) for a disposable
example. The default listener is `127.0.0.1:8080`. No database or private
directory is needed for read-only access. Writes require a service-owned
staging directory on the same mount, outside the visible tree.

Your application owns authorization. It can issue short-lived signed links
for direct GET, HEAD and PUT. Optional tus 1.0 uploads resume across restarts
and stay private until an authorized backend commits them. External changes
can replace a path at any time. Filegate provides no cross-writer locks,
stable file IDs, snapshots or index.

- [Configuration](docs-site/docs/en/configuration.md) and [security](docs-site/docs/en/security.md)
- [HTTP API](docs-site/docs/en/http-api.md) and [permissions](docs-site/docs/en/permissions.md)
- [TypeScript](docs-site/docs/en/ts-sdk.md) and [Go](docs-site/docs/en/go-sdk.md)
- [Development and tests](docs-site/docs/en/development/architecture.md)

## Previously published packages

These packages use the legacy API. Build from this checkout for the new contract.


The commands below install **v7.1.0**.
For ARM64 systems, replace `amd64` with `arm64` in both the URL and filename.

### Debian

```sh
curl -fLO https://github.com/k2b-dev/filegate/releases/download/v7.1.0/filegate_linux_amd64.deb
sudo apt install ./filegate_linux_amd64.deb
```

### Rocky Linux

```sh
curl -fLO https://github.com/k2b-dev/filegate/releases/download/v7.1.0/filegate_linux_amd64.rpm
sudo dnf install ./filegate_linux_amd64.rpm
```
