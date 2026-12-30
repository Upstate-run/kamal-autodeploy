# Threat model

What kamal-autodeploy protects, from whom, and where its guarantees end. It complements the security notes in the [README](../README.md).

## Assets

1. **Production hosts**: SSH access as the deploy user (with docker group membership this is effectively root).
2. **Application secrets** in each unit's GitHub environment, and the Kamal registry credential.
3. **The deployed version**: production must only ever run a commit that passed CI on `main`.
4. **The deploy record**: per-unit GitHub Deployments that decide what deploys next.

## Trust boundaries

| Party | Trusted for | Not trusted for |
| --- | --- | --- |
| The user's workstation and `gh` login | Running `init`, `provision`, `doctor`; reading ignored secrets files | Being online for deploys |
| GitHub (Actions, environments, Deployments API) | Holding secrets, running the deploy job, recording deploys | Fork pull requests, artifacts of other workflows |
| Commits on `main` that passed CI | Code that is deployed and executed with secrets | - |
| Pull requests, forks, other branches | Nothing | Never reach a job that has secrets |
| This project (its releases and module) | Code installed at an exact, checksum-verified version | Being online; holding anything |
| Upstate (optional) | Receiving deploy reports with its own report-only token | SSH keys, app secrets, builds; being online |

## Threats and mitigations

**A pull request or fork tries to deploy or read secrets.** The deploy workflow never runs on `pull_request` or `pull_request_target`. `workflow_run` is accepted only when the CI run's repository and head repository equal this repository, the event is `push`, the branch is `main`, the workflow name and path are expected. The SHA is then re-checked against `main`'s history (`git merge-base --is-ancestor`) before anything is selected. No artifacts from the CI run are downloaded; the deploy job checks out the commit itself.

**Deploying a commit whose CI did not pass.** Each unit requires named workflows; selection reads their runs for the exact SHA through the API and accepts only a completed `success` of a push run in this repository. Pending, failed, cancelled, skipped, neutral and absent runs are not success. Manual "deploy now" uses the same rule.

**Deploying a stale commit or rolling production back by accident.** Selection measures from each unit's last successful deploy and picks the newest green commit; a run whose commit is older than (or equal to) what is deployed skips it. The deploy job re-reads the baseline after taking the concurrency lock and skips if another run deployed this commit or a newer one, or if the commit is no longer on `main`. Trusted deployment runs share one concurrency group with `cancel-in-progress: false`, so a running deploy is never cancelled by a newer one.

**Losing an undeployed change.** Baselines advance only on a recorded `success`; a failed, cancelled or skipped deploy keeps the old baseline, so the next run includes the change. Unknown baselines and unclassified files deploy rather than skip.

**Parallel deploys on a shared kamal-proxy.** Units with the same lock are chained within a run; runs are serialized by the concurrency group. Another workflow that also deploys with Kamal is flagged by `doctor` because it would bypass this.

**Man-in-the-middle on SSH.** Host keys are pinned in `KAMAL_AUTODEPLOY_KNOWN_HOSTS` only after the user confirms a fingerprint obtained out of band (typing it, or `--host-fingerprint`); `ssh-keyscan` output is only a candidate and a mismatch stops provisioning. The deploy job writes `StrictHostKeyChecking yes` and refuses to start unless every configured host is pinned. There is no `StrictHostKeyChecking=no`. Limitation: Kamal's SSH library applies `~/.ssh/config` only when the Kamal config enables it; with Kamal's default it accepts keys for hosts that are *not* in `known_hosts`, which is why the job refuses unless every host is listed.

**Secret exposure.** Secret values are passed to `gh secret set` on stdin, never argv. The CI private key is generated in a 0700 temporary directory and deleted after it is stored. Imports read only literal values from git-ignored, untracked files, never source or evaluate them, and never print values. Existing secrets are not replaced without `--overwrite` and an interactive yes. In the workflow, each secret is mapped only into the Kamal step's environment, the written secrets file contains only `NAME=$NAME` references and is deleted afterwards, and the job summary contains SHAs, unit IDs and reasons only. The failure summary adds only the phase, exit status, duration and up to five allowlisted Kamal or Docker error messages (cut to the matched text and redacted); raw Kamal output never reaches it, so it does not depend on redaction to stay safe.

**Excess token permissions.** The workflow sets `permissions: {}` and grants per job: `select` gets `contents: read`, `actions: read`, `deployments: read`; each deploy job gets `contents: read`, `actions: read` (to recheck CI before a redeploy or rebuild), `deployments: write`, and `packages: write` only when GHCR uses `GITHUB_TOKEN`. Checkouts use `persist-credentials: false`.

**Supply chain.** Actions are pinned to full commit SHAs of releases at least two weeks old. The tool is installed with `go install module@exact-version`, verified by the Go checksum database. The optional upstate CLI is downloaded over HTTPS from `Upstate-run/cli-releases` and checked against a SHA-256 pinned in the config at `init` time (read from that release's `checksums.txt`, so it protects against later tampering, not a malicious release). Kamal comes from your Gemfile.lock or an exact `gem install -v`.

**Malicious or confusing repository content during discovery.** Discovery parses YAML with ERB replaced by a marker, caps file sizes, refuses symlinks, never runs project scripts and validates every value that reaches the generated workflow against strict patterns (commands, arguments, host names, secret names, paths). Unit inputs reach shell steps through environment variables, never through `${{ }}` interpolation into scripts; dispatch versions are validated twice.

**Overwriting hand-written work.** `init` refuses any workflow at the generated path that it did not generate, and any generated workflow whose checksum shows a hand edit (`--force` covers only the latter).

## Out of scope

- A compromised `main` branch or CI workflow: code that reaches `main` and passes CI runs with production secrets by design. Use branch protection, required reviews and environment reviewers.
- A compromised GitHub account with admin access to the repository or its environments.
- Out-of-band deploys from a laptop are not recorded and can be replaced by the next automatic deploy.
- Private networks, VPNs and self-hosted runners.
- Signing of release artifacts (checksums only, like the Upstate CLI).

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

**Direct invocation and activation.** Direct Kamal mode validates its complete config/destination arguments and the selected checkout's static hosts without interpreting or executing an unused laptop wrapper. Arbitrary extra direct arguments are rejected; wrapper mode keeps its existing bounded verification. New configurations are manually activated: the workflow omits CI-completion triggers and rejects automatic work before deployment, while explicit dispatch still requires green CI and preserves unit ordering. Omitted activation in existing configurations retains their prior automatic behavior. Publishing activation changes does not cancel older jobs already running; operators must manage those jobs explicitly when pausing a live deployment queue.

## Redeploy and rebuild

Both actions accept one input, a full 40-character commit SHA. Selection refuses it unless
the commit is an ancestor of the deploy branch head and the unit's required workflows
succeeded for it, the same CI rule as a deploy. The deploy job repeats both checks through
the API after taking the concurrency lock, and refuses if a newer run has changed the unit. It also refuses any re-run (run attempt
above 1, or unreadable), because a re-run keeps its run ID; dispatch again.
Branches, tags, pull request heads and short SHAs are not accepted.

Old code runs with today's secrets. Kamal configuration, hooks and wrappers come from the
chosen commit, so a fault or credential leak fixed later is live again during the run and
afterwards. The commit was on the deploy branch and passed CI, which is the existing trust
boundary. Selected-checkout host pinning still applies.

A redeploy trusts the registry tag. It runs whatever image carries the SHA, and anyone who
can push to the registry can replace it; the check covers the commit, not the image digest.
An image pushed by hand under that SHA is deployed too. A rebuild overwrites the tag.
Kamal removes a host's copy of an image before pulling it, so the deploy job first asks the
registry for the tag from the runner, using the image name from `<command> config` (read,
never printed) and the login from `<command> registry login --skip-remote`. No host is
contacted if that fails. The check cannot cover a tag deleted afterwards or a host that
cannot pull; either can leave that host without the image.
`--skip-push` is the only thing that keeps a redeploy from building, so a wrapper must pass
its arguments through to Kamal.

A rollback asks the registry the same question and reports the answer without acting on it,
since Kamal starts containers already on the hosts. The calls are time-limited and their
failure never fails the step. Each run that asked has a step named `Registry has the image` or
`Registry image not confirmed`, which carries no version, image name or credential.

Either action leaves the unit held, and a later manual deploy releases it. The serialized
guard also refuses a deploy job that was selected before the hold, and any re-run of a
deploy job while the unit is held (after a rollback too). Dispatch `action=deploy` to deploy
it. Database migrations are not reversed.

## Optional Tailscale transport

A unit may opt into a pinned Tailscale action using GitHub OIDC. Kamal Autodeploy exchanges identity tokens via HTTPS for a five-minute single-use ephemeral node key and gives the action only a mode-0600 temporary key-file reference. No credential values enter argv or diagnostic output; cleanup deletes the file and the action logs out. Provider bodies/transport details are withheld on errors. Only that unit job gets `id-token: write`; environment-scoped client ID/audience select a federated identity restricted by exact repository/environment subject and runner tag. Main-only environment protection remains required because environment OIDC subjects do not include a branch. The network connection is mandatory and runs after the existing selection/guard, for doctor as well as deployment. SSH authorization and host-key verification remain independent requirements. Tailnet grants must restrict the runner tag to the target SSH port; additive allow-all policy can defeat that restriction. This integration does not enable Tailscale SSH, modify server/provider firewalls, or provision tailnet access policy.

The trusted generated workflow passes `--require-tailscale` to selected-checkout verification. It checks discovered Kamal targets (including destination overlays), not just the current reviewed plan: retained public host pins cannot authorize public fallback from an older checkout.

## PR preview

The generated PR job uses `pull_request`, reads configuration from the event's
base SHA, and compares Git trees. It installs a pinned released tool and executes
no checked-out project scripts. It has only `contents: read`, no environment,
and no deployment or OIDC permissions. PR titles and bodies are passed through
environment variables, never interpolated into shell commands. Paths rendered
in the job summary are HTML-escaped.

The deployment selector is gated out of PR events. The base workflow's existing
review and branch protection boundary still applies to changes to workflow YAML.

## Automatic deployment holds

The marker is immutable commit metadata on the deploy branch's first-parent
history. Selection excludes the marker and all older candidates, while preserving
the deployment baseline. The serialized guard checks current remote commit
metadata again before creating a Deployment. A held predecessor exposes its hold
to dependent jobs so success of the guard step cannot authorize their rollout.
Manual deploy remains an explicit CI-gated override. A hold cannot stop an
already-started Kamal operation.
