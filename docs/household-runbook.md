# Household beta runbook (Ultra.cc)

How to run the family chat on your slot. Replace `USER@HOST` with your SSH
login and `PUBLIC` with your slot's web address (like
`username.hostname.usbx.me`). Don't paste real values or `server.env` into chat
or commit them.

Custom applications are not supported by Ultra. It allows private,
non-commercial family use behind a login, within its Fair Usage Policy.

## First install

Run these on your PC, in the repository:

```powershell
powershell -ExecutionPolicy Bypass -File .\deploy\ultra\package.ps1
scp -r .\bin\household USER@HOST:
```

The rest runs on the slot, over SSH.

1. Install. This starts and publishes nothing.

   ```sh
   sh ~/household/install.sh
   ```

2. Fill in the settings. Use the same service URLs and keys as on your PC, so
   Sonarr is addressed the same way. Keep them `https://` web addresses, not
   `127.0.0.1` ports: on a shared server, another user could take a local port
   and receive your keys. Set `MARMALADE_PUBLIC_ORIGIN` to `https://PUBLIC` in
   lowercase. Leave `MARMALADE_SERVE_FLAGS` alone for now.

   ```sh
   nano ~/.config/marmalade/server.env
   ```

3. Confirm the port is still free. `40414` should be listed:

   ```sh
   app-ports free
   ```

   If it isn't, pick one that is, set `MARMALADE_PORT` to it in `server.env`,
   and run `sh ~/household/install.sh` again so the Nginx file matches.

4. Check the services. The parentheses keep the keys out of your shell.

   ```sh
   (set -a; . ~/.config/marmalade/server.env; set +a; ~/.local/bin/marmalade check)
   ```

5. Optional: carry over this month's model spending before the first start. On
   the PC run `go run .\cmd\marmalade backup --output C:\marmalade-move`, copy
   only `budget.sqlite` with
   `scp C:\marmalade-move\budget.sqlite USER@HOST:.config/marmalade/`, then
   delete the folder. Don't copy `state.sqlite`: the slot starts fresh. First
   run `go run .\cmd\marmalade additions` on the PC and resolve anything it
   lists.

6. Create your own account. The password is shown once.

   ```sh
   ~/.local/bin/marmalade users --add "YourName"
   ```

7. Start it (still read-only and not yet published):

   ```sh
   systemctl --user enable --now marmalade-household
   sleep 3; tail -n 20 ~/.local/state/marmalade/marmalade.log
   ```

8. Publish it. The installer filled your home directory into this file, and it
   makes Nginx accept only Marmalade's own certificate:

   ```sh
   cp ~/.config/marmalade/nginx-marmalade.conf ~/.apps/nginx/proxy.d/marmalade.conf
   app-nginx restart
   ```

9. Check it immediately. Every line should say `ok`:

   ```sh
   sh ~/household/verify.sh https://PUBLIC/marmalade 40414
   ```

   If anything says `FAIL`, [take it offline](#take-it-offline).

   Then prove that Ultra's Nginx rejects an impostor. This stops Marmalade,
   puts a fake server with the wrong certificate on its port for 30 seconds, and
   must print `502`. If it prints `200`, take it offline. Use your port if it
   isn't `40414`.

   ```sh
   systemctl --user stop marmalade-household
   d=$(mktemp -d)
   openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 1 \
     -subj /CN=marmalade.internal -addext subjectAltName=DNS:marmalade.internal \
     -keyout "$d/key" -out "$d/cert" 2>/dev/null
   timeout 30 openssl s_server -quiet -www -accept 127.0.0.1:40414 -cert "$d/cert" -key "$d/key" &
   sleep 2
   curl -s -o /dev/null -w '%{http_code}\n' https://PUBLIC/marmalade/family
   kill $!; rm -rf "$d"
   systemctl --user start marmalade-household
   ```

10. On your phone, using mobile data, open `https://PUBLIC/marmalade/`, sign in,
    and ask "how much space is available?".

11. Turn on daily backups and take one now:

    ```sh
    systemctl --user enable --now marmalade-backup.timer
    systemctl --user start marmalade-backup.service
    ls ~/.local/state/marmalade/backups/*/
    ```

    The listing should show `COMPLETE`, `budget.sqlite` and `state.sqlite`.

## Rollout stages

1. **Read-only, you only.** Use it for a day or two. Restart it once with
   `systemctl --user restart marmalade-household` and sign in again.
2. **You add.** Stop `serve` on your PC (run one instance per Sonarr). Set
   `MARMALADE_SERVE_FLAGS=''` in `server.env`, restart, add one real series, and
   check its `added-by-` tag in Sonarr. Then try the pause below.
3. **One family member.** Create their account, send the password privately and
   share the [family guide](family-guide.md). Tell them you can read saved
   chats.
4. **Everyone else** after a stable week.

## Everyday operations

`marmalade` below means `~/.local/bin/marmalade`.

| Task | Command |
| --- | --- |
| Status and log | `systemctl --user status marmalade-household`; `tail -n 50 ~/.local/state/marmalade/marmalade.log` |
| Stop / start | `systemctl --user stop marmalade-household` / `start` |
| **Pause additions now** | `marmalade additions --disable` (stays paused after restarts) |
| Resume additions | `marmalade additions --enable`, then restart the service |
| New account | `marmalade users --add "Name"` |
| Forgotten password | `marmalade users --reset "Name"` |
| Lost phone | `marmalade users --revoke "Name"`, then `--reset` |
| Block someone | `marmalade users --disable "Name"` |
| Change a key or token | Edit `server.env`, then restart |
| Back up now | `systemctl --user start marmalade-backup.service` |

### Take it offline

```sh
rm ~/.apps/nginx/proxy.d/marmalade.conf
app-nginx restart
systemctl --user stop marmalade-household
```

### Unknown addition

Check Sonarr's series list and Activity first. Then, to see what is blocked:

```sh
(set -a; . ~/.config/marmalade/server.env; set +a; ~/.local/bin/marmalade additions)
```

Run it again with `additions --confirm` once you have checked. Never edit the
database.

### Update

Take a backup, repeat the two PC commands, then run `sh ~/household/install.sh`
and `systemctl --user restart marmalade-household`. If the Nginx file changed,
repeat step 8. Run `verify.sh` again.

### New certificate

Delete `backend.key` and `backend.crt` in `~/.config/marmalade/`, run
`sh ~/household/install.sh`, repeat step 8 and restart the service.

### Roll back

The installer prints the previous build folder. An older build refuses a
database that a newer one has upgraded, so restore the backup taken before the
update as well.

```sh
systemctl --user stop marmalade-household
ln -sfn ~/.local/opt/marmalade/OLD-VERSION ~/.local/opt/marmalade/current
```

### Restore a backup

Stop the service. Move the current databases aside, including any `-wal` and
`-shm` files, then copy both files from a folder that contains `COMPLETE`:

```sh
systemctl --user stop marmalade-household
cd ~/.config/marmalade
mkdir -p ~/marmalade-before-restore && mv *.sqlite* ~/marmalade-before-restore/
cp ~/.local/state/marmalade/backups/marmalade-TIMESTAMP/*.sqlite .
```

A restore forgets anything after the backup, including account changes,
additions and spending. Keep additions paused (`additions --disable`) until you
have compared Sonarr, your accounts and your OpenAI usage.

## Monthly

Check OpenAI spending, free space, unknown additions, and the size of
`marmalade.log`.
