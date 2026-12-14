# internal/schedule

Five-field cron validation/next-run calculation using PocketBase's parser.
Keep it side-effect free and timezone-aware. Jobs store the timezone and the
runner converts the base time before calling `Next`.
