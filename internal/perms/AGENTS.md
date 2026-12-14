# internal/perms

Permission resolution. Read `docs/PERMISSIONS.md`.

Resolution order: enabled/context -> minimum power -> roles -> groups ->
required groups -> matching grants (tool + wildcard) -> specificity -> deny
wins at equal specificity -> default policy.

Roles are platform-ish, context is room power. Do not grant a room admin
global authority over other rooms. Target-changing tools must perform an
explicit target-authority check. Keep the snapshot cache and invalidate it on
record changes.
