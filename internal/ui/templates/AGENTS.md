# internal/ui/templates

Templates are `home`, `community`, `room`, `notfound` and `base`. They consume
only `publicsite.Entry` fields from the cached snapshot. Recursive channel
lists must still respect each entry's `Listed` state.
