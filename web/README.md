# The Web interface

The Controller's Web interface (spec §9.2–§9.6): React, `@heroui/react` v3 on
its default theme, Recharts, built with Vite. `DESIGN.md` at the root of the
repository is its visual contract.

The build goes to `internal/webui/dist`, which is committed and embedded in
the Go module with `go:embed` (see `webui.go`), so building the module needs
no Node. After changing anything here, rebuild and commit the output:

```sh
make web        # pnpm install --frozen-lockfile && pnpm build
make web-check  # lint, type-check and the Vitest suite
```

CI runs both and fails when the committed build is not what the source
builds to.

To work on it against a running Controller (`example/resident` serves on
`:2017`), run `pnpm dev`: it proxies `/api` there.

The tests (`src/test`) render the whole app against a fake Controller fed
with state snapshots and pushed messages recorded from a real one
(`src/test/fixtures`).
