# kamal-autodeploy

**kamal-autodeploy is an independent open-source project. It is not made by, affiliated with or endorsed by 37signals or the Kamal project.** It generates GitHub Actions configuration that runs *your* Kamal, with *your* wrapper scripts, after *your* CI passes.

Merge a green pull request to `main`, and the Kamal services that change affects deploy on their own: a Rails-only change deploys Rails, an Edge-only change deploys Edge, a docs-only change deploys nothing, and a schema change deploys both, in order. It is continuous deployment that waits on your own CI. It is not a CI system, a hosted deploy service or a GitHub App.

- **No account, no service.** A small Go CLI writes two plain files into your repository: `.kamal-autodeploy.yml` (the reviewed plan) and `.github/workflows/kamal-autodeploy.yml` (ordinary, editable Actions YAML). Deploys never depend on this project being online beyond GitHub itself and the Go module proxy.
- **Correct change selection.** Each unit's baseline is its **last successful deploy**, recorded as a GitHub Deployment in that unit's own environment. A failed deploy, a skipped run or a docs-only merge never loses an undeployed change.
- **Conservative by default.** Unknown baseline: deploy. Files no unit claims: deploy every unit (or stop, if you choose). Missing or skipped CI is never success. Units sharing a host run one at a time.
- **Secrets stay between your machine, GitHub and your servers.** Provisioning goes through your own `gh` login; values travel only on stdin.

Works with [Upstate](https://upstate.cloud) for verified deploy receipts if you want it, and fully without it.

## Contents

- [Install](#install)
- [Readiness and onboarding output](#readiness-and-onboarding-output)
- [Quick start](#quick-start)
- [How a deploy is chosen](#how-a-deploy-is-chosen)
- [Batch merges and PR previews](#batch-merges-and-pr-previews)
- [Configuration](#configuration)
- [Manual deploy and rollback](#manual-deploy-and-rollback)
- [Redeploy an image or rebuild a commit](#redeploy-an-image-or-rebuild-a-commit)
- [SSH and secrets](#ssh-and-secrets)
- [Optional: Upstate receipts](#optional-upstate-receipts)
- [Private hosts](#private-hosts)
- [Supported and unsupported shapes](#supported-and-unsupported-shapes)
- [Security model](docs/threat-model.md)
- [Examples](#examples)

## Install

```sh
go install github.com/Upstate-run/kamal-autodeploy/cmd/kamal-autodeploy@v1.2.6
```

Published releases also provide macOS/Linux binary archives and `checksums.txt`; use those when Go is not installed locally and verify the archive checksum before use. Go installs use the module proxy and checksum database. The generated workflow pins the reviewed tool version. See [the release configuration](.goreleaser.yaml).

## Readiness and onboarding output

Before preparing a new repository, run:

```sh
kamal-autodeploy ready --direct-kamal
# Local assessment only, without GitHub requests:
kamal-autodeploy ready --offline --direct-kamal
```

`ready` reuses static discovery to list CI gates, Kamal runtime, required secret names and deployment units. It checks effective wrapper commands/arguments, rejects empty SSH target lists, and checks that current Kamal hosts/ports and SSH user match the reviewed SSH settings without rewriting that plan. It rejects duplicate CI gate names, required inputs missing from reviewed exports or known tracked file providers, and secrets-file tracking/ignore mismatches shared with doctor. It flags unresolved SSH targets, flags tracked secret commands (including `.kamal/secrets-common`), and identifies hooks and ERB whose local-file/environment dependencies need review. It never executes project code, secret commands, ERB or SSH, writes files, installs software, changes GitHub settings or dispatches workflows. Required Kamal inputs are checked before inferred registry-policy filtering. YAML secret lookups require a tracked or generated file entry as well as any backing environment export. Hook-only environment inputs do not require file entries. A tracked literal can supply an input without a CI export; command/interpolated providers and dynamic registry servers remain explicitly unverified. Ignored laptop files are not accepted as runner providers. Secret expressions and values are not printed. It prepares no app-specific edits: review those explicitly before using `init`.

With GitHub access it reuses doctor's checks for environment protections, secret presence and host pins. Missing **or inaccessible** environments are reported without assuming which caused the failure. GHCR metadata can establish package linkage, but does not prove the workflow's write permission. Output links to package settings and asks you to verify **Manage Actions access**; inherited permissions may already suffice. Add repository access only if missing. A failed metadata lookup never establishes that permission is absent.

Before `init`, `--branch` and `--direct-kamal` assess the proposed configuration. Once `.kamal-autodeploy.yml` exists, `ready` uses that reviewed configuration and refuses discovery overrides; use `doctor` for generated-workflow consistency. Exit status is nonzero for failed repository or GitHub setup checks, including setup not yet provisioned. Warnings/unknowns do not fail the command, but are not verified successes. For a new repository with missing GitHub setup, the next action is still to prepare/review the manual workflow before provisioning it. Offline checks cannot establish GitHub or runtime readiness.

Human-facing commands separate results and a **NEXT** action with blank lines. Green means verified, yellow marks warnings/unknowns/actions, and red marks failure. Labels remain readable without color. ANSI color is emitted only to a terminal, disabled by `TERM=dumb` or `NO_COLOR` (including an empty value), and never added to workflow machine output. A local doctor result does not prove runner SSH authorization; remote doctor dispatch does not prove its run succeeded. Failed local setup checks prevent remote dispatch.

## Quick start

From the root of a Kamal project with a GitHub `origin`:

```sh
kamal-autodeploy ready --direct-kamal # assess readiness; writes nothing
# Missing GitHub setup is expected on a new repo; follow the printed NEXT action.
kamal-autodeploy plan --direct-kamal  # detailed discovery + diff; writes nothing
kamal-autodeploy init --direct-kamal  # new configs default to activation: manual
git add .kamal-autodeploy.yml .github/workflows/kamal-autodeploy.yml
git commit -m "Prepare manual Kamal deployment"
kamal-autodeploy provision   # GitHub setup; execute the printed public-key authorization command
kamal-autodeploy doctor      # local + GitHub checks
# Push/review/merge these files onto the default branch. This manual workflow
# does not deploy when CI completes. Then, replacing shop with the planned unit:
kamal-autodeploy doctor --remote --unit shop
# Wait for the remote SSH check to pass, then explicitly deploy:
gh workflow run kamal-autodeploy.yml -f action=deploy -f unit=shop
# Verify production and the exact-version receipt if using Upstate. Then:
kamal-autodeploy init --activation automatic
# Review, commit and merge BOTH regenerated files to enable CI-triggered deployment.
```

`--direct-kamal` leaves laptop wrappers untouched and invokes the installed Kamal directly with explicit config/destination arguments. For `kamal: bundler`, it uses `bundle exec kamal` and the project's lockfile; `kamal: gem` uses the pinned installed gem. Wrapper-specific environment setup or other custom behavior is not carried into direct mode: express required behavior in reviewed Kamal configuration/hooks before opting in. Omit the flag to keep the existing wrapper path and its strict routing checks.

Activation and direct-init opt-in require v0.1.4 or newer (or a compatible source SHA). Explicit opt-in uses the running tool version unless `--tool-version` is supplied. New `init` configurations default to `activation: manual`. With v0.1.9+, they support manual deployment dispatch and read-only PR previews; CI checks are still required for an explicit deployment. If required CI is still pending, manual-mode operators must dispatch again after it passes; there is no automatic follow-up run. Manual dispatch retains the existing ordered reconciliation of pending units, so it may deploy other units and prerequisites as described in the dispatch confirmation. The manual setting disables CI-triggered runs, not this explicit reconciliation.

Rediscovery preserves activation from a valid existing configuration; invalid prior configuration defaults safely to manual unless explicitly overridden. Configs from earlier versions that omit `activation` remain automatic when regenerated. Use `init --activation manual` to stop future CI-triggered runs, or `init --activation automatic` to enable them. Regenerate and commit both files together. Switching modes does not cancel runs already in progress, and automatic activation itself is an operator-reviewed change; the tool does not infer successful onboarding from an earlier health check.

`init` never deploys anything. Running it again regenerates the workflow from the config and shows a diff; it refuses to overwrite a workflow it did not generate, or one you edited by hand (use `--force` for the latter only).

The plan lists every deployment unit with the exact command it will run, its config and secrets file, its path ownership, shared paths, order, CI gates, GitHub environment and lock, and three kinds of notes:

- **Review**: a conservative default was applied (for example, "services/edge/ is inside rails's build context, so Edge-only changes deploy Rails too").
- **Unknown**: something that cannot be known without running project code (ERB, templated hosts or secrets). Discovery never evaluates ERB or runs your scripts.
- **Unsupported**: a shape the workflow cannot handle yet; `init` refuses until it is resolved.

## How a deploy is chosen

The generated workflow has one `select` job and one deploy job per unit. Manual activation omits the CI trigger and rejects CI-completion events at verification, selection and guard boundaries.

1. **Trigger.** When activation is automatic, `workflow_run` after your CI workflow(s) complete, plus `workflow_dispatch`. Before checkout, the run is verified: same repository, not a fork, a `push` event, branch `main`, an expected workflow name *and* path, and a 40-character head SHA. A green pull request check never deploys.
2. **Baseline.** For each unit, the newest GitHub Deployment (task `kamal-autodeploy`) in the unit's environment that ever reached `success`. GitHub's own environment deployments (task `deploy`) are ignored.
3. **Candidate.** The newest commit on main's first-parent history (up to 25 back within the inspected first-parent history) that is newer than the baseline and whose **required workflows for that unit** all succeeded for that exact SHA on a push to main. Pending, failed, cancelled, skipped or absent runs are not success. If a newer commit is still in CI, the run waits for it (its completion starts another run). Picking the newest green commit is what makes a replaced queued run safe.
4. **Changes.** Files changed between the baseline and the candidate (`git diff --no-renames`, so a move counts for both sides). Ignore rules apply first, then the unit's `paths` and `shared` rules. Files no unit claims deploy every unit (`unclassified: deploy`, the default) or stop the run (`unclassified: stop`).
5. **Unknown means deploy.** No successful deploy yet, a history too long to read, or a baseline commit that no longer exists (force-push) all deploy the candidate, with the reason in the job summary.
6. **Order and locks.** Units deploy in `after` order; units that share a host (`lock`) are chained so they never run in parallel. A unit whose predecessor failed is skipped and keeps its baseline. Trusted deployment runs share one concurrency group with `cancel-in-progress: false`.
7. **Last check.** Each deploy job checks out the exact SHA, verifies `HEAD`, and re-reads the baseline right before Kamal: if another run deployed this commit or a newer one meanwhile, or the commit is no longer on main, it does not deploy (stale).
8. **Deploy.** `<your command> deploy --version=<sha>` with secrets from the unit's environment, then the Deployment is marked `success` or `failure`. Only success advances that unit.

Automatic failures are not retried by another CI completion for the same unit, deploy version and observed branch head. The serialized deploy guard checks GitHub Deployment records and prints why the duplicate attempt was skipped. Push a new commit or dispatch `action=deploy` for that unit to retry. A new docs-only commit can retry an older eligible version when that unit's CI is path-filtered. Explicit manual requests remain retryable; records from older tool versions without an automatic attempt key do not suppress work. Required CI must still pass before any attempt is created.

Scenarios covered by tests (`internal/selection`): first deploy, single config, destination overlays, two standalone configs with wrappers, shared host, docs-only, Rails-only, Edge-only, migration/shared paths, two rapid merges, queued-run replacement, CI failure (and skipped/cancelled CI), failed deploy then docs merge, partial success, manual deploy, rollback and hold, redeploy and rebuild, recovery after a failed rollback, stale runs, force-push, renames and deletes, path-filtered and absent CI, fork and pull-request runs, GitHub API errors and pagination.

## Batch merges and PR previews

Available with tool version v0.1.9 or newer.

Add the whitespace-delimited token `[skip-deploy]` to a landed commit's subject
or body to hold automatic deployments. Merge your first PRs with that marker,
then merge the final PR without it. CI continues on every merge. After the final
commit passes each unit's required CI, Kamal Autodeploy evaluates all changes since that
unit's last successful deployment. A pending or failed release cannot fall back
to the marked commit or an older green commit.

For PR titles or descriptions, preserve the marker in the final squash or merge
message. Editing PR text after merge has no effect. Any subsequent unmarked
green commit can release the batch. An explicit manual `action=deploy` overrides
the hold for its selected unit and still requires green CI. A hold arriving
during a queued run is checked again before Kamal starts. An active Kamal
operation continues.

Automatic candidates are restricted to the inspected first-parent history
window. An old CI trigger outside that window cannot bypass a hold. If a guard
cannot establish the current boundary within that window, it stops and asks for
a fresh CI reconciliation.

Generated workflows also run a PR preview with a read-only repository token.
Its Actions job summary shows the services affected by the PR and flags shared
or deployment configuration changes for review. The preview reads Kamal Autodeploy rules
from the PR base and reads changes from the merge base to the PR head. Proposed
rule changes take effect after merge. The summary describes PR impact; actual
deployment selection also includes outstanding changes since production's last
successful deployment and checks the merged commit's required CI.

The preview executes the pinned tool, reads Git history, and requires no
deployment environment, SSH, registry credentials, Tailscale identity, or Upstate
login. It also runs while deployment activation is manual. To inspect a PR
locally with the same behavior:

```sh
kamal-autodeploy preview --base BASE_COMMIT_SHA --head PR_HEAD_SHA
```

After upgrading Kamal Autodeploy, run `kamal-autodeploy init --tool-version v1.2.6` and
review the generated workflow to add Kamal output capture, a failure job
summary and failed-step reporting. For Upstate receipts with configuration
snapshots, optional failure excerpts and failed-step reports, add
`--upstate-cli 0.2.93` or pin a newer Upstate CLI release.

## Configuration

`.kamal-autodeploy.yml` is plain YAML, strictly validated (unknown keys are errors). The examples show complete files: [simple](examples/simple/.kamal-autodeploy.yml), [two configs, as discovered](examples/two-config/.kamal-autodeploy.yml), [two configs, reviewed](examples/two-config/reviewed/.kamal-autodeploy.yml).

| Key | Meaning |
| --- | --- |
| `activation` | `manual` or `automatic`. New init configs are manual; omitted in legacy configs means automatic. |
| `branch` | The trusted deploy branch (must be the default branch). |
| `tool_version` | Exact kamal-autodeploy version the workflow installs (tag, pseudo-version or full SHA). |
| `ci[]` | `name` and `path` of each CI workflow that can gate a deploy. |
| `unclassified` | `deploy` (every unit) or `stop` for changed files no rule claims. |
| `ignore[]` | Paths that never deploy anything. Evaluated first. |
| `shared[]` | `paths` that deploy all listed `units`. |
| `units[].id` | Unit ID (also the dispatch input and job name). |
| `units[].environment` | GitHub environment holding this unit's secrets and deployed baseline. One per unit. |
| `units[].command`, `args` | A reviewed wrapper, or direct `kamal` with config/destination routing only. `init --direct-kamal` constructs explicit `-c`/`-d` arguments. |
| `units[].requires[]` | CI workflow names that must pass for a commit before this unit deploys it. |
| `units[].after[]`, `lock` | Ordering within a run; units with the same lock never deploy in parallel. |
| `units[].paths[]` | Path ownership. Globs with `**`; `!pattern` excludes; last match wins. |
| `units[].secrets_file`, `write_secrets_file`, `secrets[]` | Kamal secrets file; whether CI writes `NAME=$NAME` references into it (ignored files) or uses it as tracked; the secret names. |
| `units[].registry_password` | `github_token` (GHCR with the job's token), `secret` (`KAMAL_REGISTRY_PASSWORD`) or `none`. |
| `units[].kamal`, `kamal_version` | `bundler` (Gemfile.lock) or `gem` with an exact version. |
| `units[].ssh` | `user`, `port`, and every `hosts` entry, so each host key can be pinned. |
| `upstate` | Optional pinned upstate CLI for receipts (see below). |

Path patterns are relative to the repository root. `*.md` matches only root-level Markdown; `**/*.md` matches everywhere. Discovery derives ownership from each config's build context and `.dockerignore`, adds the unit's own config, wrapper, Dockerfile and secrets files, and removes other units' deploy files. It cannot infer contracts between units (a schema both read): add those to `shared`.

## Manual deploy and rollback

The workflow takes `workflow_dispatch` inputs `action` (`deploy`, `rollback`, `redeploy`, `rebuild`, `doctor`), `unit` and `version`:

```sh
gh workflow run kamal-autodeploy.yml -f action=deploy -f unit=rails
gh workflow run kamal-autodeploy.yml -f action=rollback -f unit=rails -f version=<previous sha>
```

With the Upstate CLI, `upstate deploy <unit>` and `upstate rollback <unit> <version>` run the same commands through your `gh` after a confirmation and print the run URL.

- **Deploy now** deploys the newest commit on main with passing required CI, even without changes.
- **Rollback** runs `<command> rollback <version>` from main's config. Afterwards the unit is **held**: automatic deploys skip it (they would redeploy the code you rolled back) until a manual deploy.
- **Image check** (tool v1.2.5 or newer): before a rollback, the run asks your registry for that version's image and says what it found. It never stops the rollback, which uses the containers on your servers.
- **A failed rollback** leaves the running version unknown: automatic deploys stop for that unit until a manual deploy succeeds, and runs fail with an attention message until you deploy or a rollback succeeds. A rollback to a version that has no container on an app host also counts as failed (tool v1.2.3 or newer).
- Deploys run outside this workflow (from a laptop) are not seen; the baseline stays the last deploy this workflow recorded, and the next automatic deploy may replace what you deployed by hand.

## Redeploy an image or rebuild a commit

Rollback needs a container for the old version on every app host, and the image that container uses. When a host no longer has them, two other actions can put an older commit back (tool v1.2.4 or newer):

```sh
gh workflow run kamal-autodeploy.yml -f action=redeploy -f unit=rails -f version=<full commit sha>
gh workflow run kamal-autodeploy.yml -f action=rebuild -f unit=rails -f version=<full commit sha>
```

`redeploy` runs `<command> deploy --skip-push --version=<sha>`. Kamal pulls that tag from your registry onto every app host and deploys it, and nothing is built. Before that, the job logs the runner in to the registry and checks that the tag exists. If the tag is missing, or the registry cannot be asked from the runner, the run fails without changing a host. Kamal removes a host's copy of the image before it pulls, so if a pull fails on a host after this check, a rollback to that version may no longer work there. With tool v1.2.5 or newer the run also says whether it found the image. `rebuild` builds the commit and deploys it as `--version=<sha>`. The new image replaces any image already tagged with that SHA, and it may differ from the one you ran before if your build is not fully pinned.

Both need a full 40-character SHA of a commit on main whose required CI workflows passed. The deploy job checks this again just before Kamal, and refuses a re-run of either action: dispatch it again. GitHub eventually deletes old workflow runs, and a commit whose runs are gone is refused. Kamal configuration, hooks, wrapper and `Gemfile.lock` come from that commit. The unit definition and the workflow come from main.

Only the unit you name runs. Neither action reverses database migrations, so check that the older code works with your current schema. Your Kamal hooks run as in any deploy, including any that run migrations. Afterwards the unit is held as after a rollback until a manual deploy (`action=deploy`) succeeds. A failed run holds it as a failed rollback does, even when the cause was a missing image and no container changed. Re-running an earlier deploy job does not deploy a held unit. Dispatch `action=deploy` instead.

A redeploy cannot work with a registry on the GitHub runner (`registry.server: localhost`), because the runner starts empty. Use `rebuild` there.

## SSH and secrets

There are two separate SSH trust steps, and both are required:

| Item | What it proves | Where it belongs |
| --- | --- | --- |
| Server host-key fingerprint | The runner reached the intended server | Pinned host keys in the GitHub environment |
| Generated CI public key | The runner may log in as the configured SSH user | That user's `~/.ssh/authorized_keys` on every target |

`provision` generates the CI pair and uploads its private half to GitHub. It **does not install the public half on the server**: execute the printed authorization command through an existing trusted SSH connection. Keep existing authorized keys. Supplying `--host-fingerprint` completes only the first row. Local `doctor` checks secret presence and host pins; only a successful remote doctor establishes runner login access. The remote doctor requires this workflow on the default branch; publish it with manual activation first, then verify connectivity and an explicit deployment before enabling automatic triggers. If an existing CI secret is kept, its original public key must still be installed; the tool cannot recover it from GitHub's write-only secret store. A missing original public key needs an intentional paired-key replacement, not a host-pin bypass.

`kamal-autodeploy provision` does this through your own `gh`, with a yes before each change. The same steps by hand:

1. **Environment** per unit (`production-rails`), deployable from `main` only. Add required reviewers if you want a manual gate; the deploy job honours them.
2. **A dedicated CI key**, never your own: `ssh-keygen -t ed25519 -N "" -C kamal-autodeploy-ci -f ./ci_key`, add `ci_key.pub` to the deploy user's `authorized_keys` on every host, store it with `gh secret set KAMAL_AUTODEPLOY_SSH_KEY --env production-rails < ci_key`, then delete `ci_key`. Prefer a dedicated deploy user; docker group membership is effectively root.
3. **Pin each host key.** Read the fingerprint out of band (provider console: `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub`), compare with `ssh-keyscan -t ed25519 HOST | ssh-keygen -lf -`, and only if they match: `ssh-keyscan -t ed25519 HOST | gh variable set KAMAL_AUTODEPLOY_KNOWN_HOSTS --env production-rails`. The workflow uses `StrictHostKeyChecking yes` and refuses to run unless every configured host is pinned; there is no `StrictHostKeyChecking=no` anywhere.
4. **Secrets** named in the plan: `gh secret set NAME --env production-rails` reads the value from stdin. `provision --import .kamal/secrets.rails` imports literal values from an ignored file without sourcing it; values that use `$(...)` or `$VAR` are listed for you to set yourself. Existing secrets are kept unless you pass `--overwrite` and answer yes for each one in a terminal.
5. **Rails credentials** stay encrypted in the repository; CI only needs `RAILS_MASTER_KEY` (provision offers `config/credentials/production.key` or `config/master.key` when they are ignored).
6. **Registry.** GHCR images owned by the repository owner use the job's `GITHUB_TOKEN` (`packages: write` on the deploy job only). Other registries use a `KAMAL_REGISTRY_PASSWORD` secret.

In CI, a git-ignored secrets file (`.kamal/secrets.rails`) is written with `NAME=$NAME` lines only, so Kamal reads values from the step's environment; it is deleted at the end. A tracked secrets file (Rails 8 style, references only) is used as is; if it runs a command such as `$(cat config/master.key)`, change it to `$RAILS_MASTER_KEY`. External vaults keep working if their CLI is available on the runner; that is yours to add.

## Optional: Upstate receipts

If the project is connected to Upstate (committed `.upstate/*.json` and managed Kamal hooks), CI deploys can produce full Upstate receipts:

```sh
kamal-autodeploy init --upstate-cli 0.2.93   # pins the upstate CLI version + SHA-256 from Upstate-run/cli-releases
kamal-autodeploy provision                   # offers to store the environment's hook token (interactive yes only)
```

The hook token is Upstate's own report-only credential, scoped to one environment and revocable; no SSH key or app secret reaches Upstate. It is piped from `upstate credential hook` straight into `gh secret set UPSTATE_HOOK_TOKEN`, and `UPSTATE_HOOK_ENVIRONMENT`/`UPSTATE_URL` become environment variables. The deploy job then installs the pinned, checksum-verified CLI. Optional installation has a bounded download timeout and is non-blocking: failure warns and removes the temporary install directory without adding it to PATH. Kamal deploy/rollback and host verification stay strict. Everything here is skippable: without it, the hooks print one line and the deploy continues, and Upstate sees deploys only as observed version changes. Upstate being down never stops a deploy.

### Kamal output, the job summary and optional failure excerpts

Workflows generated with a tool version that supports it (`tool_version` v1.1.0 or later, or a commit pseudo-version that includes this change) also capture each unit's Kamal output, per stream, while it still prints live in the step log. The Kamal step keeps Kamal's exact exit status (pipe failures included), never fails because capturing failed (without a writable temporary directory Kamal runs uncaptured), and stores the capture in a private temporary directory that is removed afterwards.

An always-run step then runs `kamal-autodeploy failure-summary`: when Kamal failed or was interrupted it writes structured facts to the run's job summary (`$GITHUB_STEP_SUMMARY`): the phase (`deploy`, `rollback`, `redeploy` or `rebuild`), the exit status, the duration and at most five lines that match an explicit allowlist of known Kamal and Docker error messages. It never copies raw Kamal output into the summary. A matched line is cut to the matched message (at most 200 bytes) and still passes through redaction of known secrets, private key blocks and common token formats. The allowlist covers `ERROR (SSHKit::...)` style Kamal errors, `docker: Error response from daemon: ...`, `ERROR: failed to solve: ...`, `Health check against ... failed`, `Error: target failed to become healthy`, `Lock failed` and `Deploy lock already in place`. The secrets mapped into the step are redacted whatever their names or lengths. Everything else is summarised as "See the job log for full output."; the full log stays in the step log. This needs no Upstate. The step runs whenever the Kamal step ran: if capture was unavailable (for example no writable temporary directory) the summary says "No captured output was available.", the Upstate notification is links and metadata only, and Kamal's own exit status is untouched.

With Upstate receipts configured and a verified Upstate CLI 0.2.44 or newer installed by the workflow, the same step also runs `upstate hook excerpt`. The receipt links to the exact job step of this run (GitHub's `job.check_run_id`, which needs no extra permission) and records the run, job, workflow and attempt. If GitHub does not provide that job ID (for example on GitHub Enterprise Server), the receipt links to the run attempt instead and the job log prints a notice. Never a guessed ID. Upstate never stores full deploy logs. When an Upstate account owner or admin enables failure excerpts (off by default, Pro and Team), the CLI sends only allowlisted Kamal and Docker lines from the end of each stream, with redaction applied. Upstate keeps excerpts for 30 days when the receipt ends needs attention or incomplete, and discards them when the deployment verifies. Each unit invocation gets its own excerpt, bound to the operation ID `kamal-autodeploy-<run id>-<attempt>-<unit>` that the Upstate hooks already use. A run can opt out with the `log_excerpt` workflow input (`false`), which sends links and metadata only. Excerpt reporting is non-blocking. An older server without the endpoint or a missing token can skip the excerpt without affecting the deploy. The step number is computed when the workflow is generated, from the position of the Kamal deploy step in the unit job ("Set up job" is step 1), so the link needs no API call. The anchor is omitted whenever the job layout would make that number uncertain.

Coverage limits: the capture sits in the Kamal step only (not in verification, SSH checks or other steps), and a runner that is killed outright produces no finalize step.

**Failed Kamal step.** With Upstate CLI 0.2.53 or newer pinned (and a Kamal Autodeploy release that includes it), the workflow adds a step after the finalize step that runs only when the Kamal step failed. It runs `upstate hook failed`, which tells Upstate the exit status of this run (nothing else), so the receipt reads "Deployment failed" within about a minute instead of waiting out the verification deadline. It is best effort: a missing token, an older CLI or an older server is a notice and never changes the job result. Runs that succeed are unchanged.

**Who shipped.** With Upstate CLI 0.2.74 or newer pinned, deploys, redeploys and rebuilds (not rollbacks) add a step before Kamal that looks up the pull request of the deployed commit and passes its author and merger GitHub logins to Upstate, so the receipt shows who shipped. It reads pull requests with the `pull-requests: read` permission on the deploy job, sends logins only (never emails) and is best effort: a failed lookup leaves the values empty and never affects the deploy.

**Regeneration.** Existing workflows are unchanged until you regenerate: set `tool_version` to a release that includes this (or run `kamal-autodeploy init` from one), review the diff, commit it, and merge. Older pins keep the previous, uncaptured Kamal step, and the `log_excerpt` input is only added for workflows that configure Upstate receipts with CLI 0.2.44 or newer.

With an Upstate CLI release that includes `upstate hook snapshot`, the deploy job also gives each run a unique operation ID (`kamal-autodeploy-<run id>-<attempt>-<unit>`) and, just before Kamal starts, stores a sanitized fingerprint of the Kamal configuration the unit selects (its `-c` file plus `-d` overlay). The Upstate hooks of that same operation attach it to the receipt as declared, local configuration evidence, never as proof of what is running. The command reads only the repository's own config files, never executes ERB, sends nothing by itself and needs no SSH access or secrets. It is optional and fail-open: an older Upstate CLI, a missing CLI or an unreadable config just leaves the receipt showing no configuration evidence. Standalone use without Upstate is unchanged.

## Private hosts

GitHub-hosted runners need an explicit network connection to reach private hosts. For direct Tailscale peers, configure the optional [Tailscale OIDC integration](docs/tailscale.md) (v0.1.8+); public SSH can remain closed. Discovery does not assume tailnet authorization: review `tailscale.tags` and the target addresses before regenerating. Other private networks, subnet routers, bastions and custom runners are not configured by this generator.

## Supported and unsupported shapes

Supported: `config/deploy.yml` (or `deploy.yml`), destination overlays (`deploy.<dest>.yml`, one unit each), several standalone configs (`deploy.rails.yml`, `deploy.edge.yml`) with or without wrapper scripts, custom `secrets_path`, builder contexts and Dockerfiles, shared hosts and proxies, GHCR, Docker Hub and other registries with a password, bundler or gem Kamal.

Not supported yet (reported by `plan`): `ssh.proxy` jump hosts, private-network hosts without the explicit Tailscale integration, hosts or service names only known through ERB, CI workflows that are all path-filtered, a deploy branch that is not the default branch, more than one generated workflow per repository. A wrapper that also needs `-d` is flagged for review. Kamal hooks run as in any Kamal deploy; Kamal's own SSH settings (`ssh.keys`, `ssh.config`) are yours to keep consistent with the CI key.

## Examples

- [`examples/simple`](examples/simple): a conventional single-config Rails app (from [`fixtures/simple`](fixtures/simple)).
- [`examples/two-config`](examples/two-config): a two-service app with two standalone configs and wrappers on one host and kamal-proxy, as discovered and [after review](examples/two-config/reviewed/.kamal-autodeploy.yml) (from [`fixtures/two-services`](fixtures/two-services), with generic documentation-only addresses; see [testing](docs/testing.md)).

## Development

```sh
go vet ./... && go test ./...
go test ./internal/cli -update   # regenerate examples/ after an intentional generator change
```

MIT licensed. See [LICENSE](LICENSE).

### Review safety guarantees

Every trusted push CI completion reconciles the newest green commit, including failed
completions: a failed later CI run cannot replace a queued run and strand an earlier
green change. Rejected events use separate concurrency groups. Manual deploy and rollback
also reconcile pending changes for other units in the same serialized run. A doctor
request uses a separate group, checks SSH only, and never deploys any unit.

Before running Kamal, the workflow statically re-discovers the selected checkout's
config/destination and command routing and requires every actual target to be pinned.
Unresolved ERB targets, changed wrapper routing, or missing configs fail closed.
Existing environments must have a single custom branch policy for the deploy branch,
with no wildcard or tag policies; provisioning refuses unsafe environments before
accessing secrets and leaves reviewer protections intact. Environment names are compared
case-insensitively. A failed recovery deploy never clears a failed-rollback hold.

Only simple, statically understood command routing is accepted by CI host verification:
a direct `kamal` command with the discovered arguments, a minimal Bundler binstub, the
standard Bundler-generated Kamal binstub when no sibling `bin/bundle` loader exists, or a
single `exec kamal "$@"` shell wrapper with an optional literal `-c` config. Wrappers may
use the repository-root assignment shown in the examples. Other shell logic is refused;
comments never determine which config a wrapper executes. SSH ports must be literal integers.

Suppression of a previously failed automatic attempt returns a blocking guard error: the unit job remains failed and its dependants cannot deploy. It creates no new deployment record and does not run Kamal. Regression coverage includes two reconciliation runs after a shared-schema predecessor failure.

Executable wrappers must begin with a plain supported Ruby or shell shebang. Interpreter options and alternate loader programs are rejected before host pins are approved.

### First repository onboarding checks

Before the first production run:

- Authorize the generated CI public key for the configured SSH user on every target, separately from verifying server host fingerprints. Require remote doctor to pass once the workflow is on the default branch.
- Review the **committed** `.upstate/*.json` mapping when enabling receipts. Its environment ID and origin must match the configured hook environment and origin. A correct local mapping that was not committed cannot configure a fresh runner; hook credentials deliberately refuse mismatched environments.
- Review both `.kamal/secrets` and `.kamal/secrets-common` for laptop-only credential commands. A fresh runner cannot use credentials stored only in the developer's local Upstate machine store. Remove obsolete observer lookups only after confirming they are no longer needed by the app's deployment topology.
- Preserve a supported Kamal local registry/remote builder setup rather than switching registries solely for CI. With a local build context (`builder.context: .`), workflows using tool v1.2.6 or newer keep the runner's installed gems out of it; with an older `tool_version` or Bundler plugins, add `/vendor/bundle` to `.dockerignore`.
- After the first green deployment, verify an Upstate receipt for that exact deployed version and timestamp. An older verified receipt is not evidence for the new deployment. A successful Kamal job alone does not establish hook delivery, notification delivery, or independent production verification. If hooks fail open, investigate their reporting status separately.

### Private SSH over Tailscale

Deployment and remote-doctor jobs can optionally join a tailnet with ephemeral GitHub OIDC identities, allowing public SSH to stay closed. Configure `tailscale.tags` per unit and use its Tailscale address in both Kamal and `ssh.hosts`. Dedicated SSH keys and pinned host keys remain required. See [Tailscale setup](docs/tailscale.md) for environment identities, least-privilege network policy, firewall rules and first-deployment checks (v0.1.8+).

See [v1 scope and limits](docs/v1.md) before enabling automatic deployment.
