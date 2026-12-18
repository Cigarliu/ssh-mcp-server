#!/usr/bin/env bash
# Linux only. This starts a private, unprivileged loopback sshd. It never
# changes the host SSH configuration, sudo policy or authorized_keys.
set -euo pipefail
binary=$(realpath "$1")
cd "$(dirname "$0")/.."
box=$(mktemp -d "$HOME/sshmcp-qa.XXXXXXXX")
pid=""
cleanup() {
  if [[ -n "$pid" ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" || true; fi
  rm -rf -- "$box"
}
trap cleanup EXIT
ssh-keygen -t ed25519 -q -N '' -f "$box/host"
ssh-keygen -t ed25519 -q -N '' -f "$box/test"
export SSHMCP_LOCAL_SSH_HOST=127.0.0.1
SSHMCP_LOCAL_SSH_PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
SSHMCP_LOCAL_SSH_USER=$(id -un)
export SSHMCP_LOCAL_SSH_USER SSHMCP_LOCAL_SSH_PORT
export SSHMCP_LOCAL_SSH_KEY="$box/test" SSHMCP_KNOWN_HOSTS="$box/known_hosts"
echo "[127.0.0.1]:$SSHMCP_LOCAL_SSH_PORT $(cut -d' ' -f1,2 "$box/host.pub")" > "$box/known_hosts"
cat > "$box/sshd_config" <<CONFIG
ListenAddress 127.0.0.1
Port $SSHMCP_LOCAL_SSH_PORT
HostKey $box/host
AuthorizedKeysFile $box/test.pub
PidFile $box/pid
PasswordAuthentication no
KbdInteractiveAuthentication no
UsePAM no
AllowUsers $SSHMCP_LOCAL_SSH_USER
AllowTcpForwarding local
PermitOpen 127.0.0.1:$SSHMCP_LOCAL_SSH_PORT
Subsystem sftp internal-sftp
CONFIG
/usr/sbin/sshd -D -e -f "$box/sshd_config" &
pid=$!
sleep .35
kill -0 "$pid"
timeout 90 python3 scripts/qa_stdio.py "$binary"
timeout 90 python3 scripts/qa_v2.py "$binary"
