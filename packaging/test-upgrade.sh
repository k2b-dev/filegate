#!/bin/bash
# Run only inside the disposable package-test container.
set -euo pipefail
old=$1
new=$2
version=$3
case "$new" in
  *.deb)
    export DEBIAN_FRONTEND=noninteractive
    apt-get update -qq
    apt-get install -y -qq curl openssl acl "$old"
    ;;
  *.rpm) dnf install -y curl-minimal openssl diffutils "$old" ;;
  *) exit 2 ;;
esac
test "$(filegate version)" = "7.1.0"
printf '\n# Local v7 settings\n' >> /etc/filegate/conf.yaml
cp /etc/filegate/conf.yaml /tmp/conf-v7.yaml
mkdir -p /var/lib/filegate /srv/filegate/cloud
touch /var/lib/filegate/legacy-state /srv/filegate/cloud/legacy-data
chown 0:2000 /srv/filegate/cloud
chmod 2770 /srv/filegate/cloud
if [[ "$new" == *.deb ]]; then
  setfacl -m u:21001:rwx /srv/filegate/cloud
  getfacl --absolute-names --numeric /srv/filegate/cloud > /tmp/cloud.acl
  # Simulate systemd reporting a running service in this disposable container.
  mv /usr/bin/systemctl /usr/bin/systemctl.real
  printf '#!/bin/sh\nexit 0\n' > /usr/bin/systemctl
  chmod +x /usr/bin/systemctl
  if dpkg --unpack "$new" >/tmp/rejected-upgrade 2>&1; then exit 1; fi
  grep -q 'currently running' /tmp/rejected-upgrade
  grep -q 'Before rollback: uid=0 gid=2000 mode=2770' /tmp/rejected-upgrade
  test "$(/usr/bin/fg version)" = "7.1.0"
  # dpkg invokes the installed 7.1.0 postinst on abort-upgrade. Verify
  # its side effect, then restore the fixture before the supported upgrade.
  test "$(stat -c '%U:%G %a' /srv/filegate/cloud)" = "filegate:filegate 2750"
  setfacl --restore=/tmp/cloud.acl
  getfacl --absolute-names --numeric /srv/filegate/cloud | cmp /tmp/cloud.acl -
  mv /usr/bin/systemctl.real /usr/bin/systemctl
fi
case "$new" in
  *.deb) apt-get install -y -qq -o Dpkg::Options::=--force-confold "$new" ;;
  *.rpm) dnf install -y "$new" ;;
esac
test "$(filegate version)" = "$version"
cmp /tmp/conf-v7.yaml /etc/filegate/conf.yaml
test -f /var/lib/filegate/legacy-state
test -f /srv/filegate/cloud/legacy-data
test "$(stat -c '%u:%g %a' /srv/filegate/cloud)" = "0:2000 2770"
if [[ "$new" == *.deb ]]; then
  getfacl --absolute-names --numeric /srv/filegate/cloud | cmp /tmp/cloud.acl -
fi
if filegate validate >/tmp/validation 2>&1; then exit 1; fi
grep -q 'require migration' /tmp/validation

# Exercise an explicit migration to privileged execution in this container.
install -d -m 0700 /srv/filegate/private
umask 077
openssl rand -hex 32 > /etc/filegate/token
cat >/etc/filegate/conf.yaml <<'YAML'
root: /srv/filegate/cloud
read_only: false
execution: true
staging_dir: /srv/filegate/private
auth:
  token_file: /etc/filegate/token
YAML
mkdir /srv/filegate/cloud/team
chown 21001:21002 /srv/filegate/cloud/team
chmod 0711 /srv/filegate/cloud
filegate validate
filegate serve >/tmp/daemon.log 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true' EXIT
printf 'Authorization: Bearer %s\n' "$(cat /etc/filegate/token)" >/tmp/auth
curl -fsS --retry 5 --retry-connrefused -H @/tmp/auth \
  -H 'X-Filegate-Execution: {"uid":21001,"gid":21002}' \
  -X PUT --data-binary 'test' 'http://127.0.0.1:8080/v1/content?path=team/item'
test "$(stat -c %u:%g /srv/filegate/cloud/team/item)" = 21001:21002
kill -TERM "$pid"
wait "$pid"
trap - EXIT
echo "v7 upgrade, preservation and explicit execution migration passed"
