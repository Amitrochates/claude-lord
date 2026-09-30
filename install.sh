#!/usr/bin/env bash
# Build claude-lord, install it, seed the ledger, and enable the reconciler.
#
# Everything here is user-scoped: no root, no system-wide files. Uninstall with
#   systemctl --user disable --now claude-lord-scan.timer
#   systemctl --user disable claude-lord-shutdown.service
#   rm ~/.local/bin/claude-lord ~/.config/systemd/user/claude-lord-*
#   rm -rf ~/.local/state/claude-lord

set -euo pipefail
cd "$(dirname "$0")"

if [[ "$(uname -s)" != "Linux" ]]; then
  echo "claude-lord requires Linux: crash detection reads /proc/sys/kernel/random/boot_id" >&2
  exit 1
fi

BIN_DIR="${BIN_DIR:-$HOME/.local/bin}"
UNIT_DIR="${UNIT_DIR:-${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user}"

echo "==> building"
go build -o claude-lord .

echo "==> installing to $BIN_DIR"
mkdir -p "$BIN_DIR"
install -m755 claude-lord "$BIN_DIR/claude-lord"

case ":$PATH:" in
  *":$BIN_DIR:"*) ;;
  *) echo "    note: $BIN_DIR is not on your PATH" ;;
esac

echo "==> seeding ledger from existing history"
"$BIN_DIR/claude-lord" backfill

if command -v systemctl >/dev/null && systemctl --user show-environment >/dev/null 2>&1; then
  echo "==> installing systemd user units to $UNIT_DIR"
  mkdir -p "$UNIT_DIR"
  install -m644 systemd/claude-lord-scan.service    "$UNIT_DIR/"
  install -m644 systemd/claude-lord-scan.timer      "$UNIT_DIR/"
  install -m644 systemd/claude-lord-shutdown.service "$UNIT_DIR/"
  systemctl --user daemon-reload
  systemctl --user enable --now claude-lord-scan.timer
  # --now matters: the work is in ExecStop, which only runs for a unit that is
  # active. Enabling alone leaves this boot's shutdown unrecorded.
  systemctl --user enable --now claude-lord-shutdown.service
  echo "    timer: $(systemctl --user is-active claude-lord-scan.timer)"
else
  echo "==> systemd --user unavailable; run 'claude-lord scan' from cron or a"
  echo "    shell hook instead. Crash detection only needs one scan per boot,"
  echo "    but a 60s cadence keeps liveness accurate."
fi

echo "==> verifying"
"$BIN_DIR/claude-lord" doctor

cat <<'EOF'

Done. Try:
  claude-lord                       interactive picker
  claude-lord ui crashed            sessions lost to the last reboot

Optional: hooks add instant registration and precise exit reasons. See the
"Optional: hooks" section of README.md. They are NOT required — the reconciler
is the primary mechanism.
EOF
