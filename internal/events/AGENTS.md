# internal/events

Bounded in-memory event bus used by framework services and features.
Publishing must never block `/sync`; a full queue drops with a log line.
Handlers must be idempotent because Matrix batches can be redelivered and long
work must move to durable jobs.
