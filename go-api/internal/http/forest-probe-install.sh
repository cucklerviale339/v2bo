#!/usr/bin/env bash
set -euo pipefail
umask 077
API_URL=@@API_URL@@
TOKEN=@@TOKEN@@
INTERVAL=@@INTERVAL@@
DOWNLOAD_BASE=@@DOWNLOAD@@
INSTANCE=@@INSTANCE@@
case "$(uname -s)" in Linux) ;; *) echo "forest-probe only supports Linux" >&2; exit 1;; esac
case "$(uname -m)" in x86_64|amd64) ARCH=amd64;; aarch64|arm64) ARCH=arm64;; *) echo "unsupported architecture: $(uname -m)" >&2; exit 1;; esac
UNIT="forest-probe-$INSTANCE.service"
UNIT_PATH="/etc/systemd/system/$UNIT"
INSTALL_DIR="/usr/local/lib/forest-probe/$INSTANCE"
CONFIG_DIR="/etc/forest-probe/instances/$INSTANCE"
exec 9>"/run/lock/forest-probe-$INSTANCE.lock"
flock -w 60 9
TMP_DIR=$(mktemp -d)
trap 'rm -rf "$TMP_DIR"' EXIT
ARTIFACT="forest-probe-linux-$ARCH"
curl -fsSL "$DOWNLOAD_BASE/$ARCH" -o "$TMP_DIR/$ARTIFACT"
curl -fsSL "$DOWNLOAD_BASE/$ARCH.sha256" -o "$TMP_DIR/$ARTIFACT.sha256"
EXPECTED_SHA=$(awk 'NR==1 {print $1}' "$TMP_DIR/$ARTIFACT.sha256")
[[ "$EXPECTED_SHA" =~ ^[0-9a-fA-F]{64}$ ]] || { echo "invalid probe checksum" >&2; exit 1; }
ACTUAL_SHA=$(sha256sum "$TMP_DIR/$ARTIFACT" | awk '{print $1}')
[[ "$ACTUAL_SHA" == "$EXPECTED_SHA" ]] || { echo "probe checksum mismatch" >&2; exit 1; }

printf '{"api_url":"%s","token":"%s","interval":%s}\n' "$API_URL" "$TOKEN" "$INTERVAL" > "$TMP_DIR/config.json"
cat > "$TMP_DIR/service" <<'UNIT_FILE'
[Unit]
Description=Forest Probe @@INSTANCE@@
After=network-online.target
Wants=network-online.target
[Service]
Type=simple
ExecStart=/usr/local/lib/forest-probe/@@INSTANCE@@/forest-probe -config /etc/forest-probe/instances/@@INSTANCE@@/config.json@@LOCAL@@
Restart=always
RestartSec=5
[Install]
WantedBy=multi-user.target
UNIT_FILE
cat > "$TMP_DIR/uninstall" <<'REMOVE'
#!/usr/bin/env bash
set -euo pipefail
exec 9>"/run/lock/forest-probe-@@INSTANCE@@.lock"
flock -w 60 9
systemctl disable --now forest-probe-@@INSTANCE@@.service
rm -f /etc/systemd/system/forest-probe-@@INSTANCE@@.service \
      /etc/forest-probe/instances/@@INSTANCE@@/config.json \
      /usr/local/lib/forest-probe/@@INSTANCE@@/forest-probe \
      /usr/local/lib/forest-probe/@@INSTANCE@@/uninstall
rmdir /etc/forest-probe/instances/@@INSTANCE@@ /usr/local/lib/forest-probe/@@INSTANCE@@ 2>/dev/null || true
systemctl daemon-reload
REMOVE

install -d -m 0755 "$INSTALL_DIR"
install -d -m 0700 "$CONFIG_DIR"
files=("$INSTALL_DIR/forest-probe" "$CONFIG_DIR/config.json" "$UNIT_PATH" "$INSTALL_DIR/uninstall")
src=("$ARTIFACT" config.json service uninstall)
modes=(0755 0600 0644 0755)
was_enabled=0
was_active=0
if systemctl is-enabled --quiet "$UNIT"; then was_enabled=1; fi
if systemctl is-active --quiet "$UNIT"; then was_active=1; fi
for i in "${!files[@]}"; do
  file="${files[$i]}"
  if [[ -f "$file" ]]; then cp -p "$file" "$TMP_DIR/old-$i"; fi
done
rollback() {
  set +e
  systemctl stop "$UNIT" 2>/dev/null
  if (( !was_enabled )); then systemctl disable "$UNIT" 2>/dev/null; fi
  for i in "${!files[@]}"; do
    file="${files[$i]}"
    rm -f "$file.new"
    if [[ -f "$TMP_DIR/old-$i" ]]; then cp -p "$TMP_DIR/old-$i" "$file.new" && mv -f "$file.new" "$file"; else rm -f "$file"; fi
  done
  systemctl daemon-reload
  if (( was_active )); then systemctl start "$UNIT"; fi
  echo "Activation failed, restored previous files for $UNIT" >&2
  exit 1
}
trap rollback ERR INT TERM
for i in "${!files[@]}"; do
  file="${files[$i]}"
  install -m "${modes[$i]}" "$TMP_DIR/${src[$i]}" "$file.new"
  mv -f "$file.new" "$file"
done
systemctl daemon-reload
systemctl enable "$UNIT"
systemctl restart "$UNIT"
systemctl is-active --quiet "$UNIT"
trap - ERR INT TERM

# Only retire the unmodified legacy singleton for this exact endpoint.
# Never stop another site's unit, a drop-in, or a custom installation.
LEGACY_CONFIG=/etc/forest-probe/config.json
LEGACY_UNIT=/etc/systemd/system/forest-probe.service
if [[ -f "$LEGACY_CONFIG" && -f "$LEGACY_UNIT" ]]; then
  old_url=$(sed -n 's/^{"api_url":"\([^"]*\)","token":"[A-Za-z0-9._~-]*","interval":[0-9]*}$/\1/p' "$LEGACY_CONFIG")
  if [[ "${old_url%/}" == "$API_URL" ]] &&
     fragment=$(systemctl show -p FragmentPath --value forest-probe.service) &&
     [[ "$fragment" == "$LEGACY_UNIT" ]] &&
     drop_ins=$(systemctl show -p DropInPaths --value forest-probe.service) &&
     [[ -z "$drop_ins" ]] &&
     sed -e 's/^Description=Forest Probe @@INSTANCE@@$/Description=Forest Probe/' \
         -e 's|/usr/local/lib/forest-probe/@@INSTANCE@@/forest-probe|/usr/local/bin/forest-probe|' \
         -e 's|/etc/forest-probe/instances/@@INSTANCE@@/config.json|/etc/forest-probe/config.json|' \
         "$TMP_DIR/service" | cmp -s - "$LEGACY_UNIT"; then
    systemctl disable --now forest-probe.service
    echo "Retired legacy forest-probe.service for this endpoint. Its files were preserved."
  elif systemctl is-active --quiet forest-probe.service; then
    echo "Existing forest-probe.service left unchanged. Check its endpoint before disabling it." >&2
  fi
fi
echo "Active: $UNIT"
echo "Remove only this instance: sudo $INSTALL_DIR/uninstall"
