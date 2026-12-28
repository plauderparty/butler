# Butler + Tuwunel Compose examples

These are two deployment examples for running Butler beside a Tuwunel
homeserver. They pin released Butler images and are not a complete public
Tuwunel deployment: put a TLS reverse proxy in front of Tuwunel's client and
federation listeners and back up the data directories.

- [`http/`](http/) connects Butler and Tuwunel by service name on a private
  Docker network. The appservice endpoint is plain HTTP only on that network;
  Butler does not terminate TLS.
- [`unix/`](unix/) connects them in both directions through shared Unix
  sockets. Only Tuwunel's client API and Butler's dashboard use loopback TCP.

Both examples run Butler and the one-shot registration generator as UID 10001
with a dedicated shared group GID and a read-only root filesystem. The
homeserver runs as a separate UID with the same group.

## Prepare

Run these commands from the example directory. Adjust the numeric IDs if you
changed them in `.env`, and use `sudo` where needed.

```bash
cp .env.example .env
chmod 600 .env
# Edit .env: set MATRIX_CRYPTO_PICKLE_KEY and the matrix identity.
# Edit tuwunel.toml: set server_name to the same value as MATRIX_SERVER_NAME.
```

Create the writable directories. The setgid bit and dedicated group let the
two processes exchange only their registration file and sockets.

```bash
# HTTP example
install -d -m 2770 -o 10001 -g 10000 appservice
install -d -m 0700 -o 10001 -g 10000 data/butler
install -d -m 0700 -o 10002 -g 10000 data/tuwunel

# Unix example: additionally create the socket directories
install -d -m 2770 -o 10001 -g 10000 run/butler
install -d -m 2770 -o 10002 -g 10000 run/tuwunel
```

Do not make the registration file world-readable. It contains the appservice
shared tokens. The generated file is mode `0640`, owned by the shared group.

## Start and inspect

```bash
docker compose up -d
docker compose ps
docker compose logs registration
docker compose logs -f butler
```

The `registration` service runs once, generates `appservice/registration.yaml`
and preserves its tokens on later runs. Tuwunel waits for it to finish. Butler
then waits for Tuwunel and retries the Matrix connection while it starts.

Create the dashboard superuser without requiring a shell inside the minimal
image:

```bash
docker compose exec butler /app/butler \
  superuser upsert admin@example.test 'replace-with-a-long-password'
```

The dashboard is published on `127.0.0.1:${BUTLER_PORT}`. Tuwunel's client API
is published on `127.0.0.1:${TUWUNEL_PORT}` for a host reverse proxy. Neither
example publishes the appservice listener.

If the registration URL, identity or event mode changes, regenerate and
restart the homeserver so it reloads the file:

```bash
docker compose run --rm registration
docker compose restart tuwunel butler
```

Changing `MATRIX_DEVICE_ID` or `MATRIX_CRYPTO_PICKLE_KEY` after first start
breaks the encrypted-history identity. Back up `data/butler`; it contains the
PocketBase database and Matrix cryptographic state.

## Unix socket permissions

Both containers use the shared GID as their primary group. Host directories
carry the setgid bit, so Butler creates its appservice socket in `run/butler`
and Tuwunel creates its homeserver socket in `run/tuwunel` with the shared
group and mode `0660` (Butler explicitly sets that mode for its socket).
Tuwunel must use a socket mode that permits group connections; check its
startup log if Butler reports that it cannot connect.
