# Security

Butler runs as a Matrix application service with no password login. The
registration file contains long-lived secrets and must be owner-readable only.

- Invitations are accepted only from the contextual target Owner. Unknown live
  authority is verified via a quarantined temporary join; failure leaves
  immediately. DMs are accepted only from configured operators or verified
  Space/room owners.
- A channel with a declared Space parent is governed by verified Space owners,
  not by the channel's power levels. Unverified parent links fail closed.
- Owner kicks are honoured. Non-owner kicks trigger a rejoin attempt unless the
  bot is banned. Matrix itself cannot prevent a homeserver admin from kicking a
  user; this policy controls Butler's response.
- Forced joins are isolated in `internal/services/forcedjoin`, require Tuwunel's
  narrow admin join endpoint and never replace verified Space ownership. Other
  homeservers fall back to invitations.
- Public pages list only Spaces enabled by both the server switch and a Space
  Owner, hide private channels unless explicitly listed, and show only cached
  metadata/activity counts. No message content or identifiers are exposed.
- Feature code is compiled in and trusted. Do not load third-party native code.
