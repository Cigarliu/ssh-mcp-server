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
timeout 60 python3 scripts/qa_connection.py "$binary"
timeout 90 python3 scripts/qa_stdio.py "$binary"
timeout 90 python3 scripts/qa_v2.py "$binary"

# A shell-only endpoint for testing interactive authentication semantics
# without system account changes. The real identity check above is separate.
kill "$pid"
wait "$pid" || true
pid=""
sed -i '/^Subsystem /d' "$box/sshd_config"
cat > "$box/forced" <<'SCRIPT'
#!/bin/sh
export PATH="$(dirname "$0")/bin:/usr/bin:/bin"
exec /bin/sh -c "$SSH_ORIGINAL_COMMAND"
SCRIPT
mkdir "$box/bin"
cat > "$box/bin/sudo" <<'SCRIPT'
#!/bin/sh
case "$*" in *'synthetic-only'*) exit 92;; esac
if test "$1" = '-n'; then echo 'sudo: a password is required' >&2; exit 1; fi
test "$1" = '-k' && test "$2" = '-S' && test "$3" = '-p' && test "$4" = '' && test "$5" = '--' || exit 93
shift 5
IFS= read -r pw
test "$pw" = "synthetic-only ' sp ace" || exit 1
QA_ELEVATED=1 exec "$@"
SCRIPT
cat > "$box/bin/id" <<'SCRIPT'
#!/bin/sh
if test "$QA_ELEVATED" = 1; then echo 0; else echo 1000; fi
SCRIPT
cat > "$box/bin/whoami" <<'SCRIPT'
#!/bin/sh
if test "$QA_ELEVATED" = 1; then echo root; else echo qa; fi
SCRIPT
cat > "$box/bin/cat" <<'SCRIPT'
#!/bin/sh
if test "$1" = /qa/release-id; then
  if test "$QA_ELEVATED" = 1; then echo QA-RK-182; exit 0; fi
  echo 'Permission denied' >&2
  exit 1
fi
exec /bin/cat "$@"
SCRIPT
chmod 700 "$box/forced" "$box"/bin/*
echo "ForceCommand $box/forced" >> "$box/sshd_config"
/usr/sbin/sshd -D -e -f "$box/sshd_config" &
pid=$!
sleep .35
kill -0 "$pid"
timeout 60 python3 scripts/qa_sudo.py "$binary"
if [[ "${2:-}" == --live-agent ]]; then
  python3 scripts/qa_sudo.py "$binary" --live-agent
fi
