# internal/events

Normalised internal events and a bounded in-memory bus. Publishing must never
block `/sync`; a full queue drops with a log line.

Plugin subscriptions are filtered by `plugin.Registry.Allowed`. System
subscriptions (e.g. the directory refresher) bypass plugin enable/scope gates
but still match their own filters.

Handlers must be idempotent: Matrix batches can be retried. Keep handlers
short; long work belongs in a job.
