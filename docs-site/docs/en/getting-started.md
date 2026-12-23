---
title: Start a daemon
section: Start
order: 20
description: Build the development version and check a read-only directory.
---

# Start a daemon

On Linux, use the Go toolchain declared in `go.mod` and OpenSSL. Run these
commands as an ordinary user from this checkout. They create a fresh test tree
and a private token outside it.

```sh
make build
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
bin/filegate validate --config "$demo/conf.yaml"
bin/filegate serve --config "$demo/conf.yaml"
```

In a second terminal, run `curl -fsS http://127.0.0.1:8080/health`.
Expect `{"ready":true}`. Use the same configuration path with `filegate status`
to check the version and enabled features. Stop the foreground process with
Ctrl+C. For writes, follow [Configure the daemon](/docs/en/configuration).

## Previously published packages

The following commands are for the previous release only. Its configuration
and API differ from this checkout. Use the build above to try v8.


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
