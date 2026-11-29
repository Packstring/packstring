#!/usr/bin/env bash
set -euo pipefail

prefix=/usr/local
etc_dir=/etc/packstring-agent
state_dir=/var/lib/packstring-agent
unit_path=/etc/systemd/system/packstring-agent.service
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

if [[ "$(id -u)" -ne 0 ]]; then
    echo "install.sh must run as root" >&2
    exit 1
fi

uninstall=false
purge=false
for arg in "$@"; do
    case "$arg" in
        --uninstall) uninstall=true ;;
        --purge) purge=true ;;
        *) echo "unknown argument: $arg" >&2; exit 2 ;;
    esac
done
if "$purge" && ! "$uninstall"; then
    echo "--purge requires --uninstall" >&2
    exit 2
fi

if "$uninstall"; then
    systemctl disable --now packstring-agent.service 2>/dev/null || true
    rm -f "$unit_path" "$prefix/bin/packstring-agent"
    systemctl daemon-reload
    if "$purge"; then
        rm -rf -- "$state_dir" "$etc_dir"
        userdel packstring-agent 2>/dev/null || true
        groupdel packstring-agent 2>/dev/null || true
    fi
    exit 0
fi

if ! getent group packstring-agent >/dev/null; then
    groupadd --system packstring-agent
fi
if ! id packstring-agent >/dev/null 2>&1; then
    useradd --system --gid packstring-agent --home-dir "$state_dir" --no-create-home --shell /usr/sbin/nologin packstring-agent
fi
if [[ ! -x "$script_dir/packstring-agent" ]]; then
    echo "missing executable: $script_dir/packstring-agent" >&2
    exit 1
fi

install -D -m 0755 "$script_dir/packstring-agent" "$prefix/bin/packstring-agent"
install -d -m 0755 "$etc_dir"
if [[ ! -e "$etc_dir/agent.yaml" ]]; then
    install -m 0644 "$script_dir/agent.yaml" "$etc_dir/agent.yaml"
fi
install -D -m 0644 "$script_dir/packstring-agent.service" "$unit_path"
install -d -o packstring-agent -g packstring-agent -m 0700 "$state_dir"

# The user who ran this with sudo may pair desktops over SSH without sudo.
if [[ -n "${SUDO_USER:-}" && "$SUDO_USER" != root ]]; then
    usermod -aG packstring-agent "$SUDO_USER"
    echo "Added $SUDO_USER to the packstring-agent group (applies to new logins)."
fi

systemctl daemon-reload
systemctl enable packstring-agent.service
# Restart, not just start, so a reinstall runs the new binary.
systemctl restart packstring-agent.service
