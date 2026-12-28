# migrations/

One clean development baseline schema. Do not add incremental migrations while
the project is in development: replace the baseline and use a fresh database.
Never expose collection API rules; all collections are superuser-only.
