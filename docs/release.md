# Releasing

Every module of the repository is released together, under one version
number:

| Module | Directory | Tag |
|---|---|---|
| `github.com/jacexh/ultron/v3` | `.` | `v3.x.y` |
| `github.com/jacexh/ultron/attacker/fastattacker/v3` | `attacker/fastattacker` | `attacker/fastattacker/v3.x.y` |
| `github.com/jacexh/ultron/attacker/jsonrpc/v3` | `attacker/jsonrpc` | `attacker/jsonrpc/v3.x.y` |
| `github.com/jacexh/ultron/attacker/mqtt/v3` | `attacker/mqtt` | `attacker/mqtt/v3.x.y` |
| `github.com/jacexh/ultron/handler/influxdbv1/v3` | `handler/influxdbv1` | `handler/influxdbv1/v3.x.y` |
| `github.com/jacexh/ultron/example/v3` | `example` | `example/v3.x.y` |

The `/v3` suffix sits at the end of every sub-module path, so a sub-module is
tagged with its directory and the same version as the core. The modules are
the ones listed in `go.work`; `scripts/release.sh` works from that list.

Every sub-module requires the core at the version being released and replaces
it with the core in this repository (`replace github.com/jacexh/ultron/v3 =>
../..`). The `replace` only applies when building inside the repository: a
module that depends on a sub-module ignores it and gets the core at the
required version, which is tagged at the same commit. `make versions` (run in
CI) checks that all sub-modules require the same core version.

## Steps

1. Make every sub-module require the core at the new version, and commit:

   ```sh
   scripts/release.sh bump v3.1.0
   git commit -am "chore: release v3.1.0"
   ```

2. Add the release to `CHANGELOG.md`, in the same commit or the next.
3. Once that commit is on `master` and CI passed, create the tags and push
   them:

   ```sh
   scripts/release.sh tags v3.1.0            # lists them
   scripts/release.sh tags v3.1.0 --create   # creates them
   git push origin v3.1.0 attacker/fastattacker/v3.1.0 ...
   ```

v2 lives on the `v2` branch and is released from there (see
[the v3 spec, §10](spec/v3.md#10-从-v2-迁移)).
