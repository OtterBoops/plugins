# Update stopped

Arcane v3 plugin (`update-stopped`) that updates stopped (`created` / `exited`) containers without starting them whenever Arcane runs its regular updater.

## How it works

- Hooks `event.system.auto_update` (scheduled auto-updates) and `action.after.run-updater` (manual **Run Updater** clicks), guarded by a 60s cooldown + mutex.
- Pulls newer images for stopped containers via Docker Engine API (`client.FromEnv` / `/var/run/docker.sock`), skips containers that woke up during the pull (e.g. Sablier), orders `network_mode: container:<id>` dependents parent-first, updates `com.docker.compose.image`, clears conflicting `Hostname`/`Domainname` on shared-network containers, and swaps containers atomically in `Created` state without starting them.
- Respects `com.getarcaneapp.arcane.updater=false` and any comma-separated exclusions set in the plugin's form.

## Limitations

- **Private registries:** `ImagePull` runs without registry credentials, so private images return an auth error and are skipped safely without touching the container.
- **Stopped / crashed containers:** Recreated containers are always left in `created` (stopped) state and are never started.

## Issues

Report bugs or feature requests at https://github.com/OtterBoops/arcane-update-stopped/issues.
