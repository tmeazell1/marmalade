#!/bin/sh
# Installs a packaged Marmalade build under $HOME. It starts and exposes nothing.
set -eu
umask 077
src=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
(cd "$src" && sha256sum -c SHA256SUMS)
version=$(cat "$src/VERSION")
root="$HOME/.local/opt/marmalade"
dest="$root/$version"
config="$HOME/.config/marmalade"
units="$HOME/.config/systemd/user"

setting() { # name default
    value=$(sed -n "s/^$1=//p" "$config/server.env" | tail -n 1 | tr -d "'\"\r")
    printf '%s' "${value:-$2}"
}

mkdir -p "$dest" "$config" "$units" "$HOME/.local/state/marmalade" "$HOME/.local/bin"
chmod 700 "$config" "$HOME/.local/state/marmalade"
cp "$src/marmalade" "$dest/marmalade.new"
chmod 755 "$dest/marmalade.new"
# Renaming works even while this build is running; overwriting would not.
mv -f "$dest/marmalade.new" "$dest/marmalade"
previous=$(readlink "$root/current" 2>/dev/null || true)
ln -sfn "$dest" "$root/current"
ln -sfn "$root/current/marmalade" "$HOME/.local/bin/marmalade"
cp "$src/marmalade-household.service" "$src/marmalade-backup.service" "$src/marmalade-backup.timer" "$units/"
chmod 644 "$units/marmalade-household.service" "$units/marmalade-backup.service" "$units/marmalade-backup.timer"
# The certificate Nginx pins. Kept across updates; the key never leaves this account.
if [ ! -e "$config/backend.key" ] || [ ! -e "$config/backend.crt" ]; then
    openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 3650 \
        -subj /CN=marmalade.internal -addext subjectAltName=DNS:marmalade.internal \
        -keyout "$config/backend.key" -out "$config/backend.crt"
    chmod 600 "$config/backend.key" "$config/backend.crt"
    echo "Created a new certificate. Copy the Nginx file again and restart Nginx."
fi
sed "s|__HOME__|$HOME|g; s|__PORT__|$(setting MARMALADE_PORT 40414)|g; s|__BASE__|$(setting MARMALADE_BASE_PATH /marmalade)|g" \
    "$src/nginx-marmalade.conf" > "$config/nginx-marmalade.conf"
if [ ! -e "$config/server.env" ]; then
    cp "$src/server.env.example" "$config/server.env"
    chmod 600 "$config/server.env"
    echo "Created $config/server.env - fill it in before starting."
fi
systemctl --user daemon-reload

echo "Installed $version."
if [ -n "$previous" ] && [ "$previous" != "$dest" ]; then
    echo "Previous build: $previous"
    echo "Apply with: systemctl --user restart marmalade-household"
fi
