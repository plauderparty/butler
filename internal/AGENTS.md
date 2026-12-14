# internal/

Application packages in dependency order:

```
config -> pb -> pbutil
config -> matrix -> events -> directory -> ui
perms -> tools -> plugin -> plugins
app wires everything at startup
```

Do not import `app` from a library package. `app` is the composition root.
Plugins must not bypass the `plugin.Host` contract.
