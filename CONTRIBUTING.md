# Contributing

1. Keep Matrix transport in `internal/matrix` free of product policy.
2. Add features under `internal/features/<name>` using `feature.Host`; declare
   the hardcoded role in `Manifest`, register commands through the host and let
   the framework resolve targets and send replies.
3. Do not add configurable permission grants. Target authority is resolved by
   `internal/spaces` from verified Space/channel state.
4. Public output must use only the fail-closed public directory snapshot.
5. Run formatting, vet, normal and race tests before submitting.
6. During development, update the baseline migration instead of adding upgrade
   migrations; never carry obsolete schema forward.
