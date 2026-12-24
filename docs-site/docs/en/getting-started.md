---
title: Start a daemon
section: Start
order: 20
description: Install Filegate on Linux and check a read-only directory.
---

# Start a daemon

**Moving from v7?** Stop the old service and follow the
[migration guide](/docs/en/upgrade) before running the package manager.
The configuration, clients and signed links have changed.

## Install on Linux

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

Run `filegate version` to check the installed version. On a fresh install,
the service stays disabled. See [Operate Filegate](/docs/en/operations) for systemd
and container settings.

To build from source instead, run `make build` in the repository with the Go
toolchain declared in `go.mod`. Use `bin/filegate` in the commands below.

## Try a read-only directory

Run these commands as an ordinary user with OpenSSL installed. They create
a fresh test tree and a private token outside it.

```sh
umask 077
demo=$(mktemp -d)
mkdir "$demo/data"
printf 'hello\n' > "$demo/data/example.txt"
openssl rand -hex 32 > "$demo/token"
cat > "$demo/conf.yaml" <<EOF
root: $demo/data
read_only: true
auth:
  token_file: $demo/token
EOF
filegate validate --config "$demo/conf.yaml" &&
  filegate serve --config "$demo/conf.yaml"
```

In a second terminal, run `curl -fsS http://127.0.0.1:8080/health`.
Expect `{"ready":true}`. Use the same configuration path with `filegate status`
to check the version and enabled features. Stop the foreground process with
Ctrl+C. For writes, follow [Configure the daemon](/docs/en/configuration).
