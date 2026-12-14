# scripts/

Operational scripts must be safe to run repeatedly, quote paths, and never
print secrets. Release scripts follow `YY.MM.N` and must not delete the
current release tag. The UI CSS build is separate from the Go build.
