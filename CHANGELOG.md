# Changelog

All notable changes to ADE. Format following [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
versions following [Semantic Versioning](https://semver.org/). The release workflow uses the
section of each version as release notes.

## [Unreleased]

## [0.9.0] – 2026-11-29

### Added

- **Nodes page** (#152): admins add nodes (enrollment command), see them online/offline with
  labels, CPUs, memory, disk, container runtime, agent CLIs and load, with warnings, and drain or
  revoke them in the dashboard.

### Added

- **Nodes (multi-host, preview)** (#147, ADR-047/048): another machine can enroll at a hub
  (`ade node token` on the hub, `ade node enroll <hub-url> --token …` and `ade serve --role node`
  on the node). It connects outwards with a client certificate, checks the hub against the key in
  the token, and reports its capabilities and load; `ade node list|drain|revoke` on the hub.
  Configuration: `role`, `hub.listen`, `hub.public_url`, `node.labels`, `node.max_sessions`.

## [0.8.0] – 2026-11-29

### Added

- **Retry a failed run** (#131): "Retry" on the run page (or `ade run retry <run-id> [--from
  <step>]`) continues a failed or canceled run in its workspace – only the failed step runs again
  (of a parallel group only the members that didn't finish), or everything from an earlier step;
  artifacts, approved gates and costs stay. A used-up budget can be raised in the same step.
  Triggered runs comment on their issue and report their end again; "Run again for issue #N"
  starts a fresh run for the issue.

### Added

- **Resolve conflicts** (#128, ADR-046): a pull request with conflicts (or a merge that reports
  some) gets a button that merges the current base branch into the workspace and lets an agent
  resolve the conflicts; ADE then checks that no conflict markers are left, collects the branch
  and pushes the pull request again. Also on the run page.

## [0.7.0] – 2026-11-29

### Security

- **Users only work in the sandbox** (#182, ADR-045): users who aren't admins can no longer start
  agents, runs, terminals or the IDE in workspaces without sandbox, create such workspaces or
  allow their tool calls – outside the sandbox everything runs as ADE's own user, who can read
  all credentials. New workspaces of users go into the sandbox; `remote.users_without_sandbox:
  true` restores the old behaviour.

### Security

- **Security review of remote and multi-user operation** (#145): a user's IDE session now ends
  within seconds after logout, disabling the account or losing the project role (it stayed valid
  for 7 days); open terminals and event streams of users are closed the same way; lasting network
  exceptions from an approval need the maintainer role like adding one directly; the reason of a
  failed single sign-on no longer comes through the URL; opening the IDE, creating workspaces and
  stopping agents are recorded in the audit log.

### Added

- **"Running ADE for a team"** in the guide: a hardening checklist.

## [0.6.0] – 2026-11-29

### Added

- **Single sign-on with OIDC** (#165, ADR-044): with `auth.oidc` in `config.yaml` (Entra ID,
  Google, Keycloak, …) the remote listener's login page offers "Sign in with …". Accounts are
  prepared with `ade user add --email` or created at the first login (`auto_create`);
  `allowed_domains` and `allowed_groups` restrict who may log in.

## [0.5.0] – 2026-11-29

### Added

- **Audit log** (#144, ADR-043): who did what – logins (also failed ones), users, members, tokens,
  credentials (never their values), deliveries, approvals including those of the auto-merge
  policy, network exceptions, started agents and runs – with user, IP and project. Admins see it
  under **Audit**, maintainers for their projects; filter and export as JSON lines
  (`GET /api/audit`). Kept for `audit.retention` (default one year).

### Added

- **Four-eyes rule for factory gates** (#169): with `approvals.require_other_user: true` in
  `.ade/project.yaml` the user who started a run can't approve its gates; admins can approve
  anyway with a confirmation, which is logged.

## [0.4.1] – 2026-11-29

### Fixed

- **Follow-up instruction shown after the agent's answer**: a fast agent could answer before
  the timeline showed the instruction it answered. ADE now records the instruction first (and an
  error if it can't be delivered).

## [0.4.0] – 2026-11-29

### Added

- **Pushes and pull requests with your own SCM token** (#142, ADR-042): set a GitHub token or an
  Azure DevOps PAT on the Account page (or a maintainer sets one for the project). Pull requests
  you create, and those of runs you start including auto-merges, are pushed, opened and merged
  with that token.

### Changed

- With user accounts, a user's push, pull request or merge no longer uses the host's `gh` login
  or git credentials when the user has no token; set one, or `remote.share_host_credentials: true`
  to keep the old behaviour. The machine's owner and triggers are unchanged.

### Added

- **Budgets and costs per user** (#142, ADR-041): admins set a daily and a monthly budget per user
  over all projects (Users page or `ade user budget --daily <usd> --monthly <usd> <name>`). When
  one is exceeded the user's session pauses until an admin raises it. The Account page shows your
  costs today, this month and per project; the Users page shows the monthly costs per user.

## [0.3.0] – 2026-11-29

### Added

- **Self-update** (#125, ADR-040): the daemon looks for new releases at start and every 6 hours
  and the dashboard shows "Update available" in the header. One click downloads the release,
  verifies its checksum (and the build provenance if `gh` is logged in), replaces the binary and
  restarts the daemon; the old binary stays as `ade.previous`. On the command line:
  `ade update [--check] [--yes] [--rollback]`. Configuration: `update.check`, `update.prereleases`.

## [0.2.0] – 2026-11-29

### Fixed

- **Egress proxy cut off streamed answers** (#156): if a provider started its answer before the proxy had
  sent the whole request body, the response ended after the first event. The proxy now reads the
  request body while it already writes the response (full duplex).

### Added

- **Automatic releases** (#172, ADR-039): every merge to `main` with entries under `[Unreleased]`
  publishes the next version (minor for new features, patch for fixes); `[skip release]` or the
  `no-release` label skip it.
- **Credentials per user and project** (M15, #142, ADR-038): users set their own provider keys
  (Anthropic API key or subscription token, OpenAI) on the Account page, maintainers a key for
  the project. Agents and factory runs use the starting user's key, else the project's, else the
  host's (`remote.share_host_credentials` for users); in the sandbox the egress proxy injects it.
  Stored encrypted (AES-256-GCM, `data_dir/credentials.key`), never returned by the API;
  `ade credentials rotate-key` re-encrypts them with a new key.
- **Remote access** (M15, #139, ADR-034): `remote` in `config.yaml` adds a second listener with
  TLS (own certificate or a self-signed CA in `data_dir/tls`) so the dashboard and IDEs can be
  opened from other machines under `remote.public_url`. It only accepts the public host, never the
  daemon secret, sets `Secure` cookies and HSTS and limits failed logins; `ade start --remote`
  prints a one-time login link for the other machine.
- **Auto-merged page** (M14, #138): lists every gate an `auto_merge` policy approved with risk,
  reasons, result (merged, stopped with the reason, waiting) and the merge commit, detects reverts
  of auto-merged commits on the base branch, and sums up the period (`GET /api/auto-merges`). The
  merge commit of a PR merged at the provider is stored on the workspace.
- **Auto-merge by risk** (M14, #137, ADR-033): `auto_merge` in `project.yaml` approves the gate
  before the pull request on behalf of a policy when the risk is low enough, the checks passed and
  optional review conditions hold; ADE then waits for the PR's checks and merges it through the
  provider (merge, squash or rebase). Red checks, conflicts or a timeout leave the PR for a human.
  Approvals show "approved by policy" with the reasons; `auto_merge: false` in `config.yaml` and a
  pause on the project page (`/api/auto-merge`) switch it off.
- **Pull request state** (#128, ADR-032): ADE polls the PRs it created every 2 minutes through the
  provider and shows open / conflicts / checks failing / merged / closed on the workspace, the
  project page and the run ("Done – merged"); "refresh" checks right away
  (`POST /api/workspaces/{id}/pr/refresh`). A merged PR marks the workspace as delivered;
  `delivery.discard_after_merge` discards it.
- **Checks gate** (#130, ADR-031): `checks` in `project.yaml` (e.g. `make test`, `make lint`) and the
  factory step `gate: checks` – the daemon runs the commands in the workspace (in the sandbox
  container), stores `checks.json`, jumps back with `on_fail` and only creates the pull request
  when the checks passed for exactly the changes in it; the PR gets a checks table and gate cards
  show the result. `checks_required` makes the step mandatory; triggered runs require it when the
  project has checks. The `feature`, `bugfix` and `refactor` templates got a `quality` step; this
  repository runs `make test` and `make lint`.
- **Risk assessment** (M14, #136, ADR-030): the daemon rates every change `low`, `medium`,
  `high` or `critical` from fixed rules and the project's path classes (`risk` in
  `project.yaml`). Gate cards and the review panel show the level with its reasons
  (`GET /api/workspaces/{id}/risk`); factory conditions can use `risk.level` and `risk.score`,
  and runs store `risk.json`. A `risk` field in a role's structured artifact can only raise the
  level.
- **Azure DevOps work items as triggers** (M13, #134): `triggers[].issues` (new name of
  `github_issues`, which keeps working) polls the project's provider. On Azure DevOps it starts a
  run per work item with the tag, optionally filtered by `states`, `types` and `authors`
  (e-mail), comments on the work item at start and end and links it to the PR.
- **Azure DevOps** (M13, #133): projects whose `origin` is an Azure DevOps repository get pull
  requests from "Create PR" and from factory runs over the REST API, with the token from
  `scm.azure.token` in `config.yaml` (never in a workspace or container). Issues a run closes are
  linked as work items; descriptions are shortened to Azure DevOps' 4000 characters. The provider
  can also read and merge PRs (state, conflicts, branch policies), for #128 and M14.
- **SCM providers** (M13, #132, ADR-029): pull requests, issue triggers and comments go through
  the new package `internal/scm`. The provider is detected from the `origin` remote; `scm` in
  `project.yaml` sets it for GitHub Enterprise or Azure DevOps Server hosts. GitHub keeps using
  `gh`; Azure DevOps follows in #133.
- **Readable factory gates** (#123): `show` on gates lists artifacts of earlier steps that the
  approval card renders inline (Markdown without HTML, images or unsafe links). The card starts
  with key facts: review verdict, tests, changed files and lines, pass n of max, cost and a link to
  the diff. The `feature` template has a new read-only role `assessor` that writes `assessment.md`
  (recommendation, requirements check, risks) before the `final` gate; `bugfix` and `refactor`
  show their plan or fix. Roles get a "Run history" with the reasons of earlier loops.
- **Fixed headers per MCP server**: `mcp.<name>.headers` sends non-secret headers such as
  `X-MCP-Readonly: "true"` with every request; in the sandbox the egress proxy sets them and
  overwrites the client's values (#121).
- **MCP servers for agents** (M11, ADR-027): `mcp` in `config.yaml` names remote MCP servers (e.g.
  GitHub) with a token reference. Claude Code agents get them via `--mcp-config`; in the sandbox the
  egress proxy forwards `/m/<name>` and inserts the token, the container never sees it. MCP calls go
  through the approvals; read-only factory roles get no MCP servers (#116).
- **Claude subscription in the sandbox** (M11, ADR-026): `providers.anthropic.oauth_token` takes a
  token from `claude setup-token`. In the sandbox the egress proxy sends it as `Authorization:
  Bearer`, the container only sees a placeholder, and tokens are counted as with an API key;
  locally Claude Code gets it as `CLAUDE_CODE_OAUTH_TOKEN`. Credentials can now also be read from
  a file (`file:~/…`, mode 600), which suits the systemd service (#115).
- **`ade stop`** and **`ade restart`** (M11): stop the daemon of the configuration – the systemd
  service if it runs as one, otherwise the background process from `daemon.lock` – and wait until
  it has ended; `restart` starts it again, e.g. after changing `config.yaml`.
- **Documentation for 1.0** (M11): [user guide](doc/guide.md) from installation to the first
  merged result including troubleshooting, [configuration reference](doc/configuration.md) with
  every option of `config.yaml`, `.ade/project.yaml`, `.ade/sandbox.yaml` and factories (a test
  checks it against the Go structs), and a [contributor guide for adapters](doc/adapters.md).
- **Install script** (M11): `curl -fsSL https://raw.githubusercontent.com/DavidW475/ade/main/install.sh | sh`
  downloads the matching release binary, verifies the checksum, installs to `~/.local/bin` and
  warns about missing requirements (git ≥ 2.38, docker/podman, gh, claude/codex). `--service` also
  sets up the service. The script is attached to every release as well.
- **`ade install-service`** and **`ade uninstall-service`**: daemon as a systemd user service under
  WSL (`systemd=true`). The unit takes over the `PATH`, writes to the daemon log and restarts on
  failure; `ade start` uses the service if it is installed for the same configuration.
- **Releases with attestation** (M11): every tag builds binaries and the images `ade-agent-base`
  and `ade-dev` with the same version (`:X.Y.Z`), with SBOM and build provenance
  (`gh attestation verify …`). A snapshot build including `install.sh` runs in CI when the
  release configuration changes. Release process in CONTRIBUTING.md.
- **Automatic releases** (M11): if, after a merge to `main`, the top of the CHANGELOG has a new
  version `## [X.Y.Z] – YYYY-MM-DD`, `auto-release.yml` sets the tag and starts the release run.
  `scripts/changelog-version.sh` reads and checks the heading, already in the PR.
- **Factory templates** (M10): `bugfix` (reproduce the bug with a test, fix it, tests green),
  `review-only` (two reviewers in parallel, summary, no PR) and `refactor` (step by step with a
  test run after each step); `feature` with review and test in parallel and a loop back on change
  requests. New input type `branch`: the run's workspace starts from it.
- **Docker sandbox** (M5): workspaces can be created with a sandbox (switch when starting an agent
  and when creating a workspace, default `defaults.sandbox`). One container per workspace sees
  only the workspace directory (`/workspace`), runs with your UID, without capabilities and with
  limits for memory, CPU and processes. Agent sessions, terminals, setup commands, the browser IDE
  and the daemon's git commands in the workspace run inside it.
- `.ade/sandbox.yaml` (image, resources) and `sandbox.image` in the global configuration.
- Image `ghcr.io/davidw475/ade-agent-base` (Debian, git, Node.js, Python, ripgrep, Claude Code,
  openvscode-server); `make image` builds it locally.
- `ade gc` removes orphaned sandbox containers; the daemon reconciles containers on start.
- **Egress proxy** (M6): the sandbox container is attached to an internal Docker network without
  a route to the outside. The only way to the internet is a proxy container per workspace
  (`ade proxy`) that only lets through targets from `egress` in `.ade/sandbox.yaml` (presets
  `anthropic`, `github-readonly`, `npm`, `pypi`, `go-proxy`, own `allow`/`deny` entries). Changes
  apply without a restart.
- **Secret injection:** if `providers.anthropic.api_key` is set, Claude Code in the sandbox talks
  to the API through `http://proxy:8080/p/anthropic`; the proxy inserts the key.
- **Network** view in the workspace: policy, targets with allowed and blocked requests, latest
  requests.
- **Approvals** (M7): before every tool call, Claude Code asks ADE through the hook
  `ade hook pretooluse` – locally the daemon directly, in the sandbox through the egress proxy.
  Whatever the rules in `approvals` (`.ade/project.yaml`, separately for `sandbox` and `local`) do
  not allow or deny waits for a decision in the dashboard (**Approvals** page with badge, browser
  notification, display in the session). Without a decision the request counts as denied after
  `approvals.timeout` (default 10m).
- `egress.on_blocked: ask`: requests to targets that are not allowed wait for an approval
  ("Once", "For this workspace", "Always (project)", "Deny"). Blocked hosts can be allowed
  permanently with one click in the network view; the daemon stores the exceptions, the
  repository stays unchanged.
- **Adapter `codex`** (M8): Codex CLI locally and in the sandbox, with timeline (messages,
  commands, file changes) and resuming via `codex exec resume`. Codex is included in the image
  `ade-agent-base`; new egress preset `openai` (also in the defaults).
- **Secret injection for OpenAI:** with `providers.openai.api_key`, Codex in the sandbox talks to
  the API through `http://proxy:8080/p/openai/v1`; locally it gets the key as `CODEX_API_KEY`.
- **Costs:** the egress proxy reads the token usage from the API responses (Anthropic, OpenAI;
  JSON and streaming). Costs and tokens appear live in the session, the workspace, the project
  (month and total) and the project overview. Without measurement at the proxy, the CLI's report
  counts; ADE computes Codex costs from tokens. `GET /api/usage`.
- Built-in price table (estimates, as of 2026-11) and `pricing` in the global configuration to
  extend it.
- **Model aliases:** `models` in the global configuration (e.g. `opus` → provider and model ID);
  selectable in the start dialog, the provider must match the adapter.
- **Budgets:** `budget.session_usd` and `budget.monthly_usd` in `.ade/project.yaml`, per session
  also at start. When exceeded, the agent pauses (status "paused") and waits for a budget
  approval; "Raise budget" resumes it, "Deny" ends it.
- **Software factory** (M9): factories in `.ade/factories/<name>.yaml` chain role agents
  (adapter, model alias, permissions, prompt) into a run: linear steps, gates (`gate: human`) as
  an approval in the dashboard and `action: pull_request` at the end. A role's last answer becomes
  its artifact (e.g. `plan.md`) and goes to the following roles. The template `feature` ships with
  ADE (planner → approval → implementer → reviewer → approval → PR). Runs survive a daemon restart.
- **Read-only roles** (`permissions: read`) cannot change the workspace: in the sandbox an own
  container with `/workspace` read-only, without sandbox a snapshot.
- `ade run <factory> --task "…"` (with `--wait`), **Runs** pages and run view with pipeline,
  gates, artifacts and costs; start dialog in the project. `budget.max_cost_usd` and
  `budget.max_duration` per factory.
- API: `GET /api/factories`, `GET/POST /api/runs`, `GET /api/runs/{id}`,
  `POST /api/runs/{id}/cancel`, `GET /api/runs/{id}/artifacts/{name}`.
- **Factory v2** (M10): structured artifacts (JSON, optionally with a schema; the role corrects
  invalid answers up to twice), conditions (`when`), decisions with loops (`goto`,
  `max_iterations`), gates with `on_deny` (denying with a reason jumps back) and parallel steps
  (`parallel`). Earlier passes stay visible in `history`.
- **Triggers** (M10): `triggers` in `.ade/project.yaml` start runs automatically – per open GitHub
  issue with a label (polling via `gh`, comment at start and end, the PR closes the issue) or on a
  schedule (cron). Triggered runs use the sandbox by default and need a factory budget. API:
  `GET /api/projects/{id}/triggers`, `POST /api/projects/{id}/triggers/{name}/pause|resume`.

### Fixed

- **Factory: CLI errors are no longer a role's answer.** If a role's turn ends with an error (e.g.
  the Claude usage limit), the step fails with that message instead of burning the corrections
  and failing with "no valid JSON". Usage, rate and overload limits make the run wait (new run
  status `limited`) and resume the session after the reset time or with backoff; the wait survives
  a restart (#126).
- Egress exceptions “for this workspace” no longer disappear on every workspace update (WIP commit,
  end of setup, PR); they are now removed when the workspace is discarded (#79).
- Release binaries use the sandbox image with the same version (`ade-agent-base:X.Y.Z`, also for
  pre-releases `-rc.N`) instead of `:latest`; GoReleaser now writes the version with `v` into the
  binary.
- `ade gc` and the container reconciliation no longer fail when a container disappears between
  listing and inspecting (#66).

### Security

- An agent can no longer store commands in its workspace's repository configuration that the
  daemon runs on the host (filters, fsmonitor): for sandbox workspaces, WIP commit, diff and file
  contents run in the container (#41).
- Sandbox workspaces are cloned without hardlinks, so the container cannot change object files of
  the main repository.
- No API key in the sandbox container (neither in the environment nor in `docker inspect`).
  Programs that bypass the proxy reach nothing; external names do not resolve in the container.
  The proxy never connects to internal addresses (host, containers, private networks).
- **Threat model** (M11, `doc/threat-model.md`): assets, attackers, trust boundaries, attack paths
  with countermeasures and residual risks; review of gateway, proxy and container hardening.
- The database (`ade.db`, `-wal`, `-shm`) is only readable by the user; the daemon sets a data
  directory readable by others to `0700` on start.
- The proxy also blocks IPv4-compatible IPv6 addresses (`::127.0.0.1`) and site-local
  (`fec0::/10`).
- Binaries are built with Go 1.26.11 (`toolchain` in `go.mod`); so far CI used Go 1.26.0 with
  known vulnerabilities in the standard library (among others `crypto/x509`, `net/http`).
- `monaco-editor` 0.58 (DOMPurify without known vulnerabilities); `govulncheck` and `npm audit`
  on every PR and weekly (`audit.yml`).
- Factories no longer push unreviewed agent code (#103): `action: pull_request` needs a gate
  (`gate: human` without `when`) before it, after which no role with write permission runs.
  Without a gate only with `unattended: true`; if the diff then changes `.github/workflows/`,
  `.github/actions/` or `.ade/`, the run waits for an approval before the push. Gates and the
  review view highlight such changes. **Own factories without a gate before the PR only load
  again once they get a gate or `unattended: true`.**

### Changed

- **Language:** documentation, comments, messages and the dashboard are in English (#107).
- Sandbox containers get the ade binary read-only for the approval hook and are therefore
  recreated once on the next start.
- Claude Code's permission mode only applies when the approval hook is not available.
- ADE recreates sandbox containers from M5 (normal network) on the next start; files in the
  workspace stay, changes outside `/workspace` are lost.
- Invalid `.ade/sandbox.yaml`: new sandbox containers only start after it is fixed, running ones
  keep the last valid network policy.
- `make dev` builds without cgo; the daemon needs a static binary for the proxy container.
- The proxy requests responses for `/p/<provider>/` uncompressed (for token counting).
- `/api/adapters` additionally returns modes per adapter, providers and model aliases.

## [0.1.0] – 2026-11-26

First usable version: let agents work locally under WSL2, review their result and take it over.
**No sandbox yet** – agents run with your permissions; only use it in trusted repositories
(the sandbox follows with M5).

### Added

- **Daemon and dashboard** (M0): `ade start` starts the daemon on `127.0.0.1:7000` and opens the
  dashboard in the Windows browser; login with a one-time ticket, host/origin check, SQLite store,
  a single binary with embedded frontend.
- **Projects and workspaces** (M1): register repositories (`ade project add`), `.ade/project.yaml`
  with base branch and setup commands; every workspace is a local clone with its own branch
  `ade/<id>` without a remote to the main repository.
- **Agent sessions** (M2): adapters `claude` (Claude Code with `stream-json`) and `pty` (any
  command, e.g. a shell); live timeline with tool calls and costs, terminal in the browser,
  follow-up instructions, resuming after a daemon restart.
- **Browser IDE** (M3): openvscode-server per workspace at `ws-<id>.localhost:7000`, starts on
  demand and stops when idle.
- **Review and delivery** (M4):
  - At the end of every agent turn the daemon commits open changes (`ade: wip <session>`) and
    fetches the branch `ade/<id>` into the project repository.
  - Diff view with Monaco Diff Editor (side by side or inline), file list with status and line
    counts; file contents are only loaded when selected.
  - **Merge** into the base branch with a merge commit; conflicts are detected and reported
    beforehand without changing anything.
  - **Create PR**: push from the host and `gh pr create` with a generated description; later
    pushes update the PR. The agent itself has no push rights.
  - **Give feedback**: new session in the same workspace with the comment and the current diff;
    its result becomes another commit on the same branch.
  - **Discard** removes workspace, branch in the project repository, sessions, logs and IDE data.
- Release binaries for linux/amd64 and linux/arm64.

### Fixed

- Workspaces can also be created when `workspaces_dir` is on a different file system than the
  repository (#39).

[Unreleased]: https://github.com/DavidW475/ade/compare/v0.9.0...HEAD
[0.9.0]: https://github.com/DavidW475/ade/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/DavidW475/ade/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/DavidW475/ade/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/DavidW475/ade/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/DavidW475/ade/compare/v0.4.1...v0.5.0
[0.4.1]: https://github.com/DavidW475/ade/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/DavidW475/ade/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/DavidW475/ade/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/DavidW475/ade/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/DavidW475/ade/releases/tag/v0.1.0
