# Releasing

Releases are made by CI. Nobody creates a tag by hand, except the first one
of a major version.

| Module | Directory | Tag |
|---|---|---|
| `github.com/jacexh/ultron/v3` | `.` | `v3.x.y` |
| `github.com/jacexh/ultron/attacker/fastattacker/v3` | `attacker/fastattacker` | `attacker/fastattacker/v3.x.y` |
| `github.com/jacexh/ultron/attacker/jsonrpc/v3` | `attacker/jsonrpc` | `attacker/jsonrpc/v3.x.y` |
| `github.com/jacexh/ultron/attacker/mqtt/v3` | `attacker/mqtt` | `attacker/mqtt/v3.x.y` |
| `github.com/jacexh/ultron/handler/influxdbv1/v3` | `handler/influxdbv1` | `handler/influxdbv1/v3.x.y` |

The `/v3` suffix sits at the end of every sub-module path, so a sub-module is
tagged with its directory and a `v3.x.y` version. `example` is a module of
the workspace too, but it is not released: nobody imports it.

## The core

Merging a pull request into `master` releases the core, once its tests
passed (`.github/workflows/ci.yml`). The version is the highest tag there is,
bumped according to the name of the branch that was merged:

| Merged branch | Bump | Example |
|---|---|---|
| `release/…` | minor | `v3.1.4` → `v3.2.0` |
| `fix/…`, `hotfix/…`, `bugfix/…`, `feat/…`, `feature/…`, anything else | patch | `v3.1.4` → `v3.1.5` |
| `breaking/…`, `major/…` | none: not released | |

A major bump would make `v4.0.0`, which is not a version of a module whose
path ends in `/v3`: such a branch is tested and merged, not released. A
commit pushed to `master` directly, and a pull request merged by squash or
rebase, are not released either; the next merge commit releases them.

The release gets a GitHub Release with generated notes. `CHANGELOG.md` is
written by hand, in the pull request.

Automatic releases start once a `v3` tag exists. The first one is pushed by
hand:

```sh
git tag -a v3.0.0 -m v3.0.0 && git push origin v3.0.0
```

## The sub-modules

A sub-module has its own tags, and gets a new one only when it changed. After
the core is tagged `v3.x.y`, `.github/workflows/release-packages.yml` tags
every sub-module whose directory changed since its previous tag as
`<directory>/v3.x.y`, at the same commit. So a sub-module's versions are
some of the core's, in the same order: `attacker/mqtt/v3.0.4` is the
sub-module as it was when the core was `v3.0.4`.

To tag one sub-module without a change in it, for example after its previous
tag could not be made, run the *Release Packages* workflow by hand with the
core tag and the directory. `scripts/release.sh packages` does the same from
a clone.

### The core a sub-module requires

Every sub-module requires a version of the core in its `go.mod` and replaces
it with the core in this repository (`replace github.com/jacexh/ultron/v3 =>
../..`). The `replace` only applies when building inside the repository: a
module that depends on a sub-module ignores it and gets the core at the
required version.

So before it tags a sub-module, the workflow builds it against the core at
the version it requires, as released. A sub-module that needs something newer
of the core than it requires is not tagged, and the workflow fails saying so;
the other sub-modules are tagged all the same. When a change to a sub-module
uses something new in the core:

1. Merge the change to the core. It is released as, say, `v3.1.5`.
2. In the pull request that changes the sub-module, make it require that
   version:

   ```sh
   scripts/release.sh bump v3.1.5 attacker/mqtt
   ```

Both can be one pull request if the version it will be released as is known:
the core is tagged before the sub-modules are built against it.

v2 has no branch of its own: its code is at the `v2.x` tags, the last being
`v2.5.8`.
