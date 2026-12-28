# Operations

## Homeserver setup

Generate the appservice registration with `make registration` (or
`butler appservice registration`) and make the same registration YAML available
to the homeserver. Butler listens on the registered Unix socket or plain HTTP
URL and never terminates TLS itself.

The runtime bot MXID is `@<sender_localpart>:MATRIX_SERVER_NAME`. Tokens are
preserved when regenerating the registration. Generate
`MATRIX_CRYPTO_PICKLE_KEY` with `openssl rand -base64 32`; never change the
device ID or pickle key after first start.

## First start

Create a fresh development database when replacing an older build; there are
no compatibility migrations. Create the PocketBase superuser and start the
service. Invitations work only from target owners:

- invite Butler to a standalone channel as its owner;
- invite Butler to a Space as the Space owner, or to a child channel as a
  verified owner of its parent Space.

Enabling a Space feature is done by the Space owner in the Space chat:

```text
!butler bot-follow enable
!butler member-follow enable
!butler directory enable
```

In a direct chat Butler asks for the target before executing a command. The
effective forced-join or invitation fallback mode is reported when enabling
`member-follow`. An Owner can trigger it from a Space with:

```text
!butler member-follow [kalle | @kalle | @kalle:other.org] [--space !space:example.org]
```

Omitting the user queues all eligible members of the Space and its verified
sub-Spaces. Supplying one user joins that user into every verified
channel/sub-Space under the target Space without requiring Space membership.
Bare localparts use Butler's homeserver; explicit servers are preserved so
remote users who joined the Space can be invited. Tuwunel local forced joins
are used when available, otherwise invitations are sent. Bans and explicit
leaves are skipped.

## Tuwunel forced joins

Tuwunel exposes a narrow admin join endpoint. Butler uses its existing
appservice token and probes the endpoint before using it. The bot must be a
homeserver administrator for forced joins. Without this capability, member
following falls back to ordinary invitations and bot following requires an
invite for private channels. Logs clearly report the active mode.

## Public directory

The public directory is off by default. Enable the server-wide switch with
`PUBLIC_DIRECTORY_ENABLED=true`, then a Space owner enables publication with
`!butler directory enable`. Public channels are listed automatically; private
or invite-only channels require `!butler directory list`. A failed or stale
refresh hides the directory contents.

Health is exposed at `GET /healthz`. The PocketBase dashboard provides backup,
restore and operational data. Logs use component names such as `matrix`,
`guard`, `feature.bot_follow`, `feature.member_follow`, `publicsite` and
`avatar`.
