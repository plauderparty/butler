# internal/

Dependency order:

```text
config -> pb -> pbutil
config -> matrix -> events -> access/spaces -> feature -> commands/features
services/{forcedjoin,profile,avatar} -> app
app wires everything at startup
```

`app` is the composition root. Product policy belongs in features; `matrix`
only provides transport, state, E2EE and queueing. Features use `feature.Host`
for commands, permissions, storage and lifecycle.
