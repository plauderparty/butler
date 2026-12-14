# internal/app

Composition root. Startup order matters:

1. Open the shared mautrix DB.
2. Build bot, resolver, tool registry, built-ins.
3. Start event bus; construct directory and UI page registry.
4. Sync/register plugins; sync tool rows; install gates.
5. Build the web server and wire its cache invalidation.
6. Start bot, plugins, directory.
7. Register cron/invite loops.

Shutdown stops plugins, bot and bus before closing the DB. Backup restore must
close the extra DB connection. Do not register HTTP routes before `start`.
