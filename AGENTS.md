# Arcane Community Plugins

Plugins for [Arcane](https://github.com/getarcaneapp/arcane), published as a registry at [plugins.getarcane.app](https://plugins.getarcane.app). Read the [plugin documentation](https://getarcane.app/docs/plugins) before changing how a plugin talks to Arcane.

## What matters

- **Every merge ships.** Pushing to `main` builds and deploys the registry. Arcane only offers an update when a plugin's `Version` in `main.go` goes up, so raise it with every change users should get.
- **Know which environments you're changing.** `arcane.call` runs on every environment in view. Pass `{ environments: [id] }` to anything that changes state.
- **Keep changes small.** Change one plugin at a time where you can. Skip compatibility shims, pass-through wrappers, and unrelated cleanup.

## Before you start

- Never run Git commands that change state unless asked.
- Plugins run as native code on the user's machine. Request only the `Permissions` a plugin needs and keep secrets out of logs and results.

## How a plugin is laid out

Each folder in `plugins/` is one plugin, and its name must match the plugin `ID`.

- `main.go` registers the plugin: metadata, commands, hooks, and frontend.
- `go.mod` is only needed for external Go dependencies. Without one, the CLI supplies the SDK.
- `package.json`, `vite.config.ts`, and `src/` hold the page, if there is one. It builds to a single `dist/index.html`, which `Frontend.Entry` points to. Keep it under 2 MiB.

`scripts/build-registry.ts` packages every folder into `build/`. Never edit or commit `build/`, `dist/`, or `.svelte-kit/`.

## Build the UI

- Use Svelte 5 runes and the shared components from [`@getarcaneapp/ui`](https://www.npmjs.com/package/@getarcaneapp/ui) for buttons, inputs, selects, switches, tables, badges, alerts, and tooltips. Don't write your own version of one that exists.
- Use Tailwind classes and theme colors such as `text-muted-foreground` for layout. Avoid `<style>` blocks and fixed colors, which don't follow the user's theme.
- Wrap the page in `Tooltip.Provider`. Add one `ButtonTooltip` if it has icon-only buttons.
- Add your own page padding, except in the `dashboard.widget` target.
- Show the server's error message, and list `failedEnvironments` instead of hiding them. Errors come from the parent page, so read `message` instead of checking `instanceof Error`.
- To add a page to a plugin, copy the setup from `plugins/plugin-storage`.

## Verify the change

You need Go 1.27+, `golangci-lint`, Node.js 26, [Vite+](https://viteplus.dev) (`vp`), and `arcane-cli`.

1. Run `vp install --frozen-lockfile`, or `vp install` after changing dependencies.
2. Run `vp run lint` and `vp run type-check` for the scripts and pages.
3. Run `scripts/each-plugin.sh golangci-lint run ./...` and `scripts/each-plugin.sh go test ./...`. The script covers every plugin, with or without a `go.mod`. `.golangci.yml` is an exact copy of Arcane's, so change it there first and fix findings in the code.
4. Run `vp run check:versions` to confirm that every plugin you changed has a higher `Version` than `main`.
5. Run `arcane-cli plugin build ./plugins/<id>` to package one plugin, or `vp run generate` for the whole registry. Delete any ZIP this leaves in the repo root.
6. For UI changes, upload the ZIP to a test Arcane and check light mode, dark mode, and a narrow window.
7. Report what passed, what you observed, and what you couldn't verify.

GitHub Actions runs steps 2 to 4 on pull requests, and Depot CI packages the registry. On `main`, Depot CI repeats steps 2 and 3 separately. A failed check never blocks the registry from building or deploying. Keep the `go` and `frontend` jobs in `.github/workflows/ci.yml` and `.depot/workflows/ci.yml` the same.

## Pull requests

Only open a PR when asked. Use a conventional title scoped to the plugin, like `fix(plugin-dns-sync): only update DNS when containers change`. Include before and after screenshots for UI changes.
