# internal/jobs

Scheduler for one-shot/interval/cron jobs. Jobs re-check the creator's
membership and permission at run time using `ToolSpecFor`, then deliver
through the outbox. Permission loss follows `permission_policy`; never bypass
it. Long work must be a job, not a command.
