# Matrix specification and MSC conformance

Butler targets Matrix v1.19. This table records the specifications used by the
implementation and the deliberately supported subset.

| Feature | Specification | Wire identifiers | Implementation |
|---|---|---|---|
| Appservice ephemeral events | MSC2409 (merged) | `receive_ephemeral` | `internal/appservice/registration.go`, transaction handling |
| Appservice to-device events | MSC4203 | `to_device`; unstable `de.sorunome.msc2409.to_device` | `internal/matrix/event_transport.go` |
| Encrypted appservice bookkeeping | MSC3202 | `device_lists`, `device_one_time_keys_count`, `device_unused_fallback_key_types`; unstable `org.matrix.msc3202.*` | `internal/matrix/event_transport.go` |
| Appservice device management | MSC4190 | `io.element.msc4190` registration flag, device create/delete | `internal/appservice/registration.go`, `internal/matrix/crypto_identity.go` |
| Appservice device masquerading | MSC4326 | `device_id` assertion on appservice client requests | `internal/matrix/crypto_identity.go`, `internal/matrix/crypto.go` |
| MatrixRTC membership and slots | MSC4143 (Matrix v1.19) | `m.rtc.slot`, `m.rtc.member` | `internal/matrix/callpresence.go` |
| Sticky events | MSC4354 (Matrix v1.19) | `sticky.duration_ms`, `unsigned.sticky_duration_remaining_ms`, sync `sticky.events` | `internal/mautrixcompat/`, `internal/matrix/callpresence.go` |
| Call room type | MSC3417 (unstable) | `org.matrix.msc3417.call` | `internal/matrix/state.go`, temporary voice-room creation in `internal/matrix/roommanage.go` |

## Appservice boundaries

MSC4203 owns to-device delivery. Its historical unstable JSON prefix still
contains `msc2409` because the proposal was split from MSC2409; it is not an
MSC2409 feature. MSC3202 owns device-list and key-count transaction extensions.
MSC4326 owns per-request device masquerading, while MSC4190 owns device
creation and deletion. The appservice `as_token` is the only credential path;
Butler does not fall back to `m.login.application_service` device tokens.

Butler does not publish fallback one-time keys, so it accepts MSC3202 fallback
key usage reports but has no crypto state to update for them.

## MatrixRTC presence scope

The public directory displays call presence only. It validates MatrixRTC
membership against an open `m.rtc.slot` for the `m.call` application, required
membership fields, sender room membership, sticky expiry, and the encrypted-room
rules. Sticky events are consumed from appservice transactions, the `/sync`
sticky section, and a bounded per-room initial-sync bootstrap after joining a
room. It does not implement media transport, WebRTC signalling, MatrixRTC key
distribution or session history.

Legacy MSC3401 `m.call.member` presence is not supported. Butler's code consumes
the stable MSC4354 fields; pre-standardisation field names are not part of its
protocol contract.

## mautrix compatibility

The pinned mautrix release predates the stable MSC4354 field names. The
`internal/mautrixcompat` adapter translates only the stable JSON field names
into the names that the dependency's event structs decode. Butler's domain
code consumes the stable semantics; event content is never rewritten.
