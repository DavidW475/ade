# Architecture decisions (ADRs)

Short form: context → decision → consequences. Append new decisions at the bottom; mark outdated
ones as *superseded by ADR-xxx* instead of deleting them.

## ADR-001: Daemon + web UI instead of a desktop app

- **Context:** agents run for a long time; the UI should be pleasant on Windows. WSLg windows have
  quirks (scaling, clipboard, window frames).
- **Decision:** a daemon in WSL, the UI in the Windows browser via `localhost`.
- **Consequences:** no WSLg needed; agents survive closing the UI; a desktop wrapper (e.g. Wails)
  remains possible later. The security of the localhost server must be taken seriously (ADR-008).

## ADR-002: Go for the backend

- **Context:** many processes, PTYs, Docker, proxy, concurrency; simple distribution desired.
- **Decision:** Go, one static binary with an embedded frontend.
- **Consequences:** the Docker and proxy ecosystem in Go is mature; the proxy can live in the
  same binary (`ade proxy`).

## ADR-003: openvscode-server as the browser IDE

- **Context:** VS Code experience in the browser, open source, without maintaining an own fork.
- **Decision:** openvscode-server (MIT) per workspace; extensions from Open VSX.
- **Consequences:** no Microsoft marketplace, no proprietary Microsoft extensions (e.g. Pylance,
  remote extensions). The alternative code-server stays interchangeable.

## ADR-004: Subdomain routing for IDEs

- **Context:** VS Code under a sub-path is error-prone; several IDEs should not share
  cookies/storage.
- **Decision:** `ws-<id>.localhost:7000` instead of `/ide/<id>/`.
- **Consequences:** own origin per IDE; the auth cookie must be set for the subdomain (token
  handover on the first call).

## ADR-005: Workspace = local Git clone instead of worktree

- **Context:** a `git worktree` points to the main repository through a `.git` file. In the
  container this only works if the main repository is mounted as well – then the agent could
  change its hooks, configuration and other branches.
- **Decision:** `git clone --local` per workspace (objects via hardlink, therefore cheap); the
  daemon fetches results into the main repository with `git fetch`.
- **Consequences:** one mechanism for local and sandbox; full isolation; somewhat more disk space
  for working files.

## ADR-006: Network isolation through an internal Docker network + proxy container

- **Context:** `HTTP_PROXY` is only a request to programs.
- **Decision:** agent containers only in an `--internal` network; the only exit is the proxy
  container with an allowlist.
- **Consequences:** isolation is enforced; programs without proxy support have no network
  (intended). The DNS behavior must be checked.

## ADR-007: Secrets via proxy injection

- **Context:** agents can be manipulated through prompt injection.
- **Decision:** API keys stay in the daemon/proxy; agent CLIs talk to the proxy through base URLs,
  and the proxy inserts the key. Git push only by the daemon.
- **Consequences:** keys cannot be read from the container; token counting and budgets are
  possible at the proxy. CLIs without a base URL option need special treatment.

## ADR-008: localhost hardening

- **Context:** every website in the browser can send requests to `localhost` (CSRF, DNS
  rebinding).
- **Decision:** bind only `127.0.0.1`, `Host` and `Origin` check, session cookie via a one-time
  token from `ade start`.
- **Consequences:** a bit more effort at start; a basic requirement because the daemon can execute
  code.

## ADR-009: License Apache-2.0

- **Context:** open source on GitHub; usage as broad as possible; dependencies are MIT/Apache.
- **Decision:** Apache-2.0 (patent clause, compatible with all planned dependencies).
- **Consequences:** commercial use and closed forks are allowed. License notices of the
  dependencies (openvscode-server, Monaco, xterm.js …) are shipped (`NOTICE`/image labels).
  Trademarks (VS Code, Claude, Docker) not in the product name.

## ADR-010: Provider access only via API keys or official CLIs

- **Context:** providers usually do not allow third-party applications to use subscription logins
  (e.g. Claude Pro/Max, ChatGPT Plus) for their own purposes.
- **Decision:** ADE uses the user's API keys or starts official CLIs that the user installed and
  logged in to themselves. ADE does not build own subscription login flows.
- **Consequences:** check the current terms of use of the supported providers before every
  release.

## ADR-011: Claude Code as a process with stream-json input and output

- **Context:** for a timeline ADE needs structured events; follow-up instructions should be
  possible without a restart, and a session should be resumable after a daemon restart.
- **Decision:** the `claude` adapter starts `claude -p --input-format stream-json
  --output-format stream-json --verbose` with pipes (no PTY). Instructions go to stdin as JSON
  lines; the process stays alive between turns (status `idle`). The `session_id` from the output
  is stored; after the process ends, `--resume <id>` continues the conversation. If the daemon
  stops, sessions count as `interrupted` and are not continued.
- **Consequences:** a follow-up instruction during a turn is handled afterwards. No terminal stream
  for Claude sessions; whoever wants to work interactively opens a `pty` terminal in the same
  workspace. Until M7, permissions go through `--permission-mode` (default in the dashboard:
  `acceptEdits`); in print mode the CLI rejects tools that would need a confirmation. The
  stream-json format is not formally specified: the parser ignores unknown lines, tests use
  recorded output (`internal/agent/adapter/claude/testdata`).

## ADR-012: Browser IDE locally with a pinned openvscode-server version and an own subdomain session

- **Context:** until M5 the IDE runs without a container. openvscode-server is not installed and
  not distributed through a package manager. The IDE executes code (terminal, extensions) and must
  not be able to control the dashboard.
- **Decision:** ADE downloads a pinned version (`ide.Version`, checksum per architecture in the
  code) on first start to `<data_dir>/ide/` and aborts on a wrong checksum; `ide.binary` in the
  configuration replaces the download. Per workspace a process runs on `127.0.0.1` with a free port
  and a random connection token that is only stored in a file (`--connection-token-file`). The
  gateway sets the token cookie `vscode-tkn` itself. Login to `ws-<id>.localhost` through a one-time
  ticket from `POST /api/workspaces/{id}/ide/ticket` that is bound to the workspace and the
  dashboard session; it is exchanged for a host-only cookie `ade_ide` (HttpOnly, `SameSite=Lax`).
  Logging out of the dashboard also ends the IDE sessions. All IDEs share the extensions; settings
  and server data are per workspace. Without an open connection ADE stops an IDE after
  `ide.idle_timeout` (default 15 min).
- **Consequences:** Lax instead of Strict, because `localhost` and `ws-<id>.localhost` are
  different sites and the jump from the dashboard is a cross-site navigation. Origin check: on an
  IDE subdomain only its own origin is allowed, on the dashboard no IDE. The dashboard CSP does not
  apply to IDE subdomains. The IDE inherits the same filtered environment as agents (no
  `GH_TOKEN`, no `SSH_AUTH_SOCK`). VS Code loads webviews from `vscode-cdn.net`, which needs
  internet. When raising the version, both checksums must be recomputed.

## ADR-013: Delivery into the project repository by the daemon

- **Context:** until M3 ADE only read the project repository (ADR-005). For review and delivery
  (M4) an agent's result must get there without giving the agent access to the repository or push
  rights, and without changing the user's working tree unasked.
- **Decision:** the daemon writes into the project repository only through `internal/git` and
  only like this:
  1. without a user action exclusively `refs/heads/ade/<id>` (WIP commit in the workspace, then
     `fetch` with a force refspec – the namespace `ade/*` belongs to ADE);
  2. "Merge": always a merge commit (`--no-ff`). Conflicts are detected beforehand with
     `git merge-tree --write-tree`; then nothing changes. If the base branch is checked out,
     `git merge` runs in that working tree (git itself refuses the merge when local changes are
     touched), otherwise `commit-tree` + `update-ref` with the expected old value;
  3. "Create PR": `git push origin ade/<id>` and `gh pr create` with the user's credentials on the
     host;
  4. "Discard": `git branch -D ade/<id>` (not if the branch is checked out).
  Commands in the workspace run with `core.hooksPath=/dev/null` and `core.fsmonitor=false`,
  commits without a signature. If there is no Git identity, ADE commits as `ADE <ade@localhost>`.
- **Consequences:** Git ≥ 2.38 is required. Merge commits in the main repository go through the
  user's hooks and signing setting like a normal `git merge`. An agent can store further commands
  in the workspace's repository configuration (e.g. clean filters) that run during the daemon's
  WIP commit; until the sandbox (M5) agents run with user permissions anyway, after that the daemon
  must ignore this configuration or commit in the container (#41). The Monaco editor is bundled
  locally (no CDN, dashboard CSP only `'self'`) and loaded as its own chunk only on the workspace
  page.

## ADR-014: Docker sandbox through the Docker CLI, the daemon's git in the container

- **Context:** M5 isolates agent, setup and IDE in one container per workspace. For that ADE needs
  container management, `docker exec` with a PTY and signals to processes in the container. In
  addition the daemon runs git commands in the workspace, whose repository configuration belongs
  to the agent (#41).
- **Decision:**
  1. ADE calls the **Docker CLI** (like the git binary), not the Go client. `docker exec -it` runs
     in the same PTY code as local processes, the CLI passes on size changes, and no big
     dependency is added.
  2. Container `ade-ws-<id>`: the only mount is the workspace as `/workspace`, user = UID/GID of
     the user, `--cap-drop ALL`, `no-new-privileges`, `--init`, limits from `.ade/sandbox.yaml`
     (read from the project repository), main process `sleep infinity`. Labels `ade.managed`,
     `ade.workspace`, `ade.data_dir`; `ade.data_dir` separates several ADE instances.
  3. Since the CLI does not pass signals to `docker exec`, ADE ends processes in the container by
     their environment (`ADE_SESSION_ID=<id>` or `ADE_IDE_OWNER`): a small script in the container
     signals all processes with this variable – like a process group.
  4. Environment variables go to `docker exec --env KEY` without a value and with their value into
     the CLI's environment, so that e.g. API keys do not show up in the process list.
  5. Sandbox is a property of the workspace (set at creation). Sandbox workspaces are cloned
     without hardlinks: shared inodes would allow the container to overwrite object files of the
     main repository.
  6. **#41:** for sandbox workspaces all of the daemon's git commands in the workspace (WIP
     commit, diff, file contents, temporary index) run in the container via `docker exec`
     (`git.Worktree` with runner). Filters, fsmonitor or hooks from the workspace configuration
     therefore only take effect in the sandbox. The `fetch` into the main repository still runs on
     the host; `upload-pack` does not run commands from the repository configuration.
  7. On daemon start orphaned containers are removed and the others stopped (ends processes of
     the last run); they start again on demand. When stopping, the daemon stops its containers.
     `ade gc` removes orphaned containers even without a running daemon.
  8. The IDE runs in the container on port 3000, Docker publishes it only on `127.0.0.1`.
- **Consequences:** every git query of a sandbox workspace costs a few `docker exec`
  (~50–100 ms). The workspace list starts no containers and shows no change counts for stopped
  ones. Until M6 the container has a normal network; an API key from the configuration is
  readable in the container. Rootless Docker and different UIDs work, but the file owners in the
  workspace only match the user with classic Docker.

## ADR-015: Egress proxy as its own container, secret injection through the control API

- **Context:** M6 restricts the sandbox's network to approved targets and keeps API keys out of
  the container (doc/sandbox.md). Docker does not publish ports for containers in `--internal`
  networks, and the daemon only listens on the host's `127.0.0.1`.
- **Decision:**
  1. Per workspace an internal network `ade-ws-<id>` and a proxy container `ade-proxy-<id>` in the
     shared network `ade-egress` (without traffic between containers) and in the internal network
     (alias `proxy`). The isolation is enforced by the network; `HTTP(S)_PROXY` is a convenience.
  2. The proxy is `ade proxy` from the same binary: the daemon copies its (static) binary to
     `<data_dir>/sandbox/ade-proxy` and mounts it read-only into the default image. Proxy and
     daemon therefore always have the same version, without an own image.
  3. The daemon controls the proxy through an HTTP control API on a published port (`127.0.0.1`),
     protected by a random token per container (passed through the Docker CLI's environment, not
     in the process list). Policy and keys only go through it; the proxy keeps them in memory.
     The daemon collects events by long polling.
  4. The daemon reaches the IDE through a TCP forwarding of the proxy to `agent:3000`.
  5. The proxy never connects to internal addresses; the IP is checked at `connect`.
  6. External DNS resolution in the agent container is additionally disabled via
     `--dns 192.0.2.1`.
  7. Containers from M5 (without label `ade.net`) are recreated on the next start.
  8. With an invalid `sandbox.yaml` the defaults do not apply: running proxies keep the last valid
     policy, new containers do not start.
- **Consequences:** one additional container (~10 MB RAM) per running workspace. The daemon must
  be built without cgo (`make build`, `make dev`); it reports a dynamically linked binary at start.
  Without TLS interception the allowlist only applies at host level. If programs other than agent
  sessions (IDE terminal) use the Anthropic API, they use the CLI's own login through the
  allowlist.

## ADR-016: Approvals through a PreToolUse hook, in the sandbox through the egress proxy

- **Context:** M7 lets a human decide about critical tool calls and network exceptions,
  asynchronously in the dashboard. Claude Code runs in print mode (ADR-011) and rejects tools that
  would need a question without a hook. The proxy container does not reach the daemon (it only
  listens on the host's `127.0.0.1`), but the daemon reaches the proxy through the control API
  (ADR-015). The daemon only changes a project's main repository during delivery.
- **Decision:**
  1. The Claude adapter registers `ade hook pretooluse` via `--settings` as a `PreToolUse` hook for
     all tools. The hook always answers `allow` or `deny`, `deny` on any error (fail closed). Its
     timeout is `approvals.timeout` plus some margin.
  2. The daemon decides: first the rules from `approvals` in `.ade/project.yaml` (deny → ask →
     allow, separately for sandbox and local, defaults: everything in the sandbox, locally reading
     and editing files in the workspace), otherwise an approval in the queue that blocks until the
     decision or the timeout. Bash allow rules never match compound commands; path patterns apply
     relative to the workspace, locally after resolving symlinks. With an invalid `project.yaml` no
     rule allows anything.
  3. Locally the hook calls `POST /api/hook/pretooluse` with a token per session (only valid for
     questions of this session, ends with the process).
  4. In the sandbox the ade binary is mounted read-only at `/opt/ade/ade`; the hook asks
     `http://proxy:8080/ade/hook/pretooluse`. The proxy holds the question, the daemon collects open
     questions by long polling through the control API (`GET /questions`) and answers them
     (`POST /questions/{id}`). The same queue carries egress questions with
     `egress.on_blocked: ask`: the request waits (default 2 min), equal targets share one
     question, after "Deny" the proxy does not ask again until it restarts.
  5. The daemon stores egress approvals "for this workspace" and "always (project)" as exceptions
     in SQLite and adds them to the policy instead of changing `.ade/sandbox.yaml` in the main
     repository. Wildcards still belong in the file.
  6. Open approvals of an earlier daemon run count as expired at start.
- **Consequences:** every tool call costs a process start and a local HTTP request. Containers
  without the hook binary are recreated once (`ade.net=proxy-2`); the state in the container file
  system is lost (e.g. a subscription login under `/home/ade`). The CLI's permission mode only
  applies when no hook is available. Terminal sessions (`pty`) have no hook. Exceptions from the
  dashboard are not in the repository; the network view shows them and can remove them.

## ADR-017: Costs from one source per session, budgets through pause and approval

- **Context:** M8 should show costs per session and enforce budgets, also for CLIs that do not
  report USD (Codex). In the sandbox the egress proxy sees every API response when it inserts the
  key (ADR-007); Claude Code reports its costs itself at the end of every turn. Both together would
  count twice. Codex ignores `OPENAI_BASE_URL`, and `codex exec` handles one instruction per
  process with cumulative token counts per conversation.
- **Decision:**
  1. Every usage is an entry in `usage` (on the project, not the workspace, so monthly budgets
     include discarded workspaces) and is added to the session. Per session one source applies: if
     the proxy measures (sandbox with secret injection for the adapter's provider), only it counts,
     otherwise the CLI's report. Proxy usage without a measuring session only counts for the
     workspace.
  2. The proxy reads the responses of `/p/<provider>/` while passing them through (JSON up to
     16 MiB, SSE line by line) and requests them uncompressed for that. It only reports tokens and
     model; the daemon computes USD with a built-in, overridable price table (prefix of the model
     ID, longest match).
  3. Codex gets the proxy base URL as an own provider via `-c`; the parser offsets its cumulative
     numbers against the session's tokens counted up to the process start.
  4. The daemon checks budgets (session, the project's calendar month) after every usage. When
     exceeded, it ends the process (status `paused`) and creates an approval of kind `budget`
     (24 h). Allowing raises the budget by one step and resumes the session; denying or expiry ends
     it (`stopped`).
- **Consequences:** costs from the price table are estimates; unknown models only count tokens and
  are marked. A budget only takes effect after the response that exceeds it (a running request is
  not aborted); without the proxy only at the end of a turn. Whatever bypasses the proxy
  (subscription login via CONNECT) cannot be counted. Pausing ends the process; only adapters with
  resume can continue.

## ADR-018: Factory runs from normal sessions, artifacts outside the workspace, read-only roles through an own container

- **Context:** M9 chains role agents into a run (doc/factory.md). Every role should stay a normal
  session (timeline, approvals, costs, sandbox), the run should survive a daemon restart, and
  read-only roles must not change the shared workspace. A running container cannot be remounted
  afterwards; `docker exec` cannot add mounts.
- **Decision:**
  1. The runner (`internal/factory`) keeps the state in `runs` and `run_steps` and advances it
     under a lock per run. It is driven by status changes of the sessions (listener on the agent
     manager), decisions at gates, a tick and the start. The definition is stored as JSON at start.
  2. A role is done when its session becomes `idle` or `done`. Its last answer is the artifact; ADE
     stores it under `<data_dir>/runs/<id>/` (not `.ade/runs/` in the workspace as planned before)
     and passes it to the following roles in the prompt. A waiting agent is ended as soon as the
     step is done; the workspace is saved in the process.
  3. Gates are approvals of kind `gate` (7 days). After a restart the runner recreates open gates
     and resumes interrupted sessions.
  4. In the sandbox, read-only roles run in a second container per workspace (`ade-ws-<id>-ro`,
     role `reader`) with `/workspace` as a read-only bind mount, in the same internal network
     behind the same proxy. Without a sandbox they work in a snapshot (`git clone --shared` of the
     workspace) under `<data_dir>/snapshots/<session>`; the adapters additionally block their write
     tools.
  5. Sandbox applies to the whole run, not per role (one workspace).
- **Consequences:** in M9 artifacts are free text; several or structured artifacts per role come
  with M10. Without a sandbox "read-only" is an agreement, not protection: an agent with Bash
  access can write outside the snapshot (like any local agent). The reader container doubles a
  workspace's memory needs while a read-only role runs; it stays until the workspace is stopped or
  discarded. A time limit makes the run fail instead of asking for an approval.

## ADR-019: Loops as new passes, an own expression language and a schema subset

- **Context:** M10 brings structured artifacts, conditions and jumps back to factories
  (doc/factory.md). Earlier passes should stay traceable, dependencies few, and a condition from
  the repository must not be able to do anything but compare values.
- **Decision:**
  1. Every execution of a step is its own row in `run_steps` (`pos` = position in the flow,
     `iteration` = pass). A jump back creates new rows for the positions from the target to the
     jumping step. The API returns the latest execution per position (`steps`, `steps[current]`
     stays the current step) and the older ones under `history`.
  2. Artifacts are stored as the latest version under `<data_dir>/runs/<id>/<name>` and per pass
     under `iterations/<n>/<name>`.
  3. Conditions are an own small language (paths, literals, comparisons, `&& || !`, `len`), not a
     script and not a library like CEL or expr: no access to anything but the artifacts, no loops,
     no functions except `len`.
  4. Schemas are a checked subset of JSON Schema without `$ref`, `oneOf`, `pattern` etc.; unknown
     keywords are an error when loading instead of being silently ignored.
  5. Invalid structured answers go back to the same session as a follow-up instruction (at most
     two corrections) instead of restarting the role.
- **Consequences:** `max_iterations` counts the passes of a step, not of a specific loop; nested
  loops share the count. Whoever needs regular expressions or references in schemas has to do
  without until an extension. The number of rows per run grows with the passes (at most
  `max_iterations` × steps).

## ADR-020: Triggers by polling through gh, state in SQLite, sandbox and budget as default

- **Context:** M10 should start runs from GitHub issues with a label and on a schedule. The daemon
  only listens on `127.0.0.1` and is not reachable from GitHub. Issue texts are untrusted input.
- **Decision:**
  1. GitHub issues are polled with `gh issue list` in the main repository (default every
     5 minutes), not by webhook. Login and repository come from `gh` and the remote, ADE stores no
     token.
  2. The triggers are configured in `.ade/project.yaml`; their state (paused, last poll or last
     date, last error) and the triggered runs (`trigger_runs`, key issue number or date) are in
     SQLite. An issue never starts two runs.
  3. Schedules use an own cron parser (`internal/cron`, 5 fields and short forms), no library.
     After a pause at most the last date is caught up.
  4. Triggered runs use the sandbox by default and only run with `budget.max_cost_usd` in the
     factory; both can be explicitly disabled per trigger (`sandbox: false`,
     `allow_unbudgeted: true`).
- **Consequences:** a run starts up to one interval after labeling. Without `gh auth login` the
  error shows at the trigger in the dashboard. `authors` checks the author of the issue, not who
  set the label (`gh issue list` does not provide that); in public repositories `authors` is
  therefore strongly recommended.

## ADR-021: Background service as a systemd user unit with the PATH taken over

- **Context:** under WSL with systemd the daemon should run without `ade start`. User services do
  not inherit the shell's environment; git, docker, gh, claude and codex are often in
  `~/.local/bin`, `~/.npm-global/bin` or similar. A daemon outside systemd holds the lock of the
  data directory.
- **Decision:**
  1. `ade install-service` writes `~/.config/systemd/user/ade.service` with an absolute binary
     path, a fixed configuration and the current `PATH` (`Environment=`). Further variables,
     especially secrets, do not go into the unit; the configuration is there for that.
  2. stdout/stderr go to the normal daemon log via `StandardOutput=append:`, so troubleshooting and
     the messages of `ade start` stay the same (systemd ≥ 240).
  3. `Restart=on-failure`; ADE does not enable lingering itself (needs root), it only points it
     out.
  4. If a daemon is already running outside systemd, `install-service` aborts with the PID instead
     of sending the service into a restart loop.
  5. `ade start` starts the service via `systemctl --user start` if the unit is installed for the
     same configuration (comment line `# ade-config:` in the unit), otherwise its own background
     process as before.
- **Consequences:** after a new binary path or a changed `PATH`, `install-service` must run again
  (it overwrites the unit and restarts). An SSH agent of the shell is not available to the
  service; pushes need credentials that work without an agent (e.g. `gh auth setup-git`).

## ADR-022: Binary and images in the same release run, same version, attestation

- **Context:** by default the binary uses `ade-agent-base:<version>`. The image workflow only ran
  on changes under `images/` (the `paths` filter also applies to tags), so a release without image
  changes would have referenced an image tag that does not exist. In addition GoReleaser wrote the
  version into the binary without `v`; `DefaultImage` did not recognize it and fell back to
  `:latest`.
- **Decision:**
  1. `release.yml` calls `images.yml` as a reusable workflow (`workflow_call`) in parallel to
     GoReleaser. The release does not wait for the images; a failure turns the run red and can be
     repeated on its own.
  2. Image tag `X.Y.Z` or `X.Y.Z-rc.N` without `v`, binary version with `v` (like
     `git describe`). `DefaultImage` maps `vX.Y.Z[-alpha|beta|rc.N]` to this tag; everything else
     (development, snapshots) uses `:latest`.
  3. Binaries: SPDX SBOM per archive (syft) and build provenance over `checksums.txt`. Images:
     BuildKit SBOM and provenance plus a GitHub attestation in the registry. Verify with
     `gh attestation verify`.
  4. A snapshot build with `install.sh` against the local `dist/` runs in PRs that change the
     release configuration.
- **Consequences:** a release can be published briefly without the matching image until the image
  job is done. There are no signatures with an own key (cosign); the attestation depends on
  GitHub's Sigstore instance and the identity of the workflow.

## ADR-023: Rootless Docker and Podman behind the same Docker CLI

- **Context:** the sandbox calls the Docker CLI (ADR-014) and starts processes with the user's
  UID. Under rootless Docker this UID ends up in the subuid range on the host: files the agent
  creates belong to a foreign UID, and the proxy binary that only the user can read is not
  executable in the container. Podman understands almost the same CLI, but not every Docker
  option. Without delegated cgroup controllers Docker sometimes drops resource limits with only a
  warning (#94).
- **Decision:**
  1. No own backend per runtime: ADE stays with the Docker CLI syntax; `sandbox.docker` may also
     be `podman`. ADE detects the runtime from `info --format '{{json .}}'` (Podman JSON has
     `host`, rootless Docker reports `name=rootless` in `SecurityOptions`).
  2. UID mapping per runtime for agent, reader and proxy containers and `docker exec`: rootful
     unchanged `--user UID:GID`; rootless Docker `--user 0:0` (root in the user namespace = the
     user on the host, without capabilities); rootless Podman `--user UID:GID --userns keep-id`.
  3. Under rootless Docker ADE sets `IS_SANDBOX=1`, so Claude Code allows `bypassPermissions` as
     root – the container is the sandbox.
  4. If a cgroup controller is missing (`memory`, `cpu`, `pids`), `Ensure` aborts with a clear
     message before creating a container. Silently dropping limits would be a weaker sandbox than
     the configuration promises.
  5. Docker-specific options only where they apply: `enable_icc=false` for `ade-egress` only under
     Docker. ADE reads networks via `network inspect` (JSON), because the `ls` formats differ.
  6. A CI job additionally runs the sandbox integration tests under rootless Docker and rootless
     Podman (in the runner's systemd user manager, as on a desktop).
- **Consequences:** under Podman the proxies in `ade-egress` can reach each other; an agent still
  only reaches its own proxy, which rejects internal targets. Under rootless Docker agent CLIs run
  as root in the container. Existing containers do not need to be recreated: `docker exec --user`
  follows the detected runtime.

## ADR-024: Automatic releases from the CHANGELOG

- **Context:** so far the maintainer set the tag by hand after the CHANGELOG PR (ADR-022). The
  section in the CHANGELOG is required anyway (release notes) and names version and date; the tag
  is a second, error-prone step.
- **Decision:**
  1. The top version heading `## [X.Y.Z] – YYYY-MM-DD` in `CHANGELOG.md` counts (also
     `X.Y.Z-rc.N`). `scripts/changelog-version.sh` reads it with a regex and checks the format, the
     date and that the version is newer than the one below (SemVer, `rc` before the full release).
  2. `auto-release.yml` runs on every push to `main` that changes `CHANGELOG.md`. If the tag
     `vX.Y.Z` is missing, the workflow sets it (annotated) on exactly this commit and calls
     `release.yml` as a reusable workflow. If the tag already exists, nothing happens.
  3. The direct call is necessary because a tag pushed with `GITHUB_TOKEN` starts no workflows;
     this way neither a PAT nor a GitHub app is needed. `release.yml` and `images.yml` therefore
     take the version from `inputs.tag` instead of `github.ref`.
  4. The path through a manually pushed tag remains. A manual start of `auto-release.yml` catches
     up on a release if the tag exists but the release is missing.
  5. CI checks the CHANGELOG headings already in the PR.
- **Consequences:** whoever merges a version heading into `main` publishes. That is the approval
  step: the CHANGELOG PR needs the same care as the tag used to. A wrong heading cannot be taken
  back after the merge, only replaced by a new version. Tag protection rules in the repository must
  allow `github-actions[bot]` to create tags.

## ADR-025: English as the project language

- **Context:** until M11 docs, comments, messages and the UI were German. For 1.0 ADE should be
  usable and open to contributions for an international audience (#107).
- **Decision:** docs, code comments, error and log messages, CLI output and the dashboard are in
  English. The changelog section is called `[Unreleased]`; `scripts/changelog-version.sh` skips
  it. The switch happens in several PRs (docs, backend, dashboard).
- **Consequences:** historic issues, PRs and commit messages stay German. Tests that compare
  messages change with them. Links to doc headings changed with the translation.

## ADR-026: Claude subscription token through the egress proxy

- **Context:** in the sandbox Claude Code needed an API key; with a subscription only a `/login`
  per container was possible, whose credentials every agent in it can read (#51, #115).
- **Decision:** `providers.anthropic.oauth_token` takes a token the user creates with the official
  CLI (`claude setup-token`). ADE does not build a login flow of its own (ADR-010). In the sandbox
  the token is handled like an API key: the proxy keeps it, recognizes it by the prefix
  `sk-ant-oat` and sends it as `Authorization: Bearer`; the container only gets
  `CLAUDE_CODE_OAUTH_TOKEN=<placeholder>` and `ANTHROPIC_BASE_URL` to the proxy. Locally Claude
  Code gets the token as `CLAUDE_CODE_OAUTH_TOKEN`. New reference form `file:PATH` (mode 600),
  because the systemd service does not see shell variables.
- **Consequences:** like with an API key, every process in the agent container can use the
  subscription through the proxy; usage limits and terms of use of the subscription apply. Costs
  in the dashboard are estimates at API prices. If Anthropic changes the token format or the
  beta flag, the proxy needs an update.

## ADR-027: Remote MCP servers from the global configuration, tokens in the proxy

- **Context:** in the sandbox Claude Code sees neither the user's `~/.claude.json` nor Docker, so
  MCP servers configured on the host are missing (#116). Tokens for them must not enter the
  container, and a project repository must not be able to point agents at arbitrary servers
  with the user's tokens.
- **Decision:** `mcp` in the global `config.yaml` names remote MCP servers (streamable HTTP,
  `https` only) with a token reference. ADE passes them to Claude Code with `--mcp-config`. In the
  sandbox the URL is `http://proxy:8080/m/<name>` and the egress proxy inserts the token; locally
  the token goes through an environment variable (`${VAR}` in the header), never as an argument.
  Only adapters with the approval hook get MCP servers, so every MCP call passes through the
  approval rules; read-only factory roles get none.
- **Consequences:** stdio MCP servers (local processes) and per-project MCP servers are not
  supported. With a token that allows writing, agents can write through MCP tools; the docs
  recommend read-only tokens and `ask` rules. Every process in the container can use the
  configured servers through the proxy, like the provider APIs.

## ADR-028: Usage limits make a factory step wait (run status `limited`)

- **Context:** when a CLI turn ended with an error such as the Claude subscription limit, the
  runner took the error text as the role's answer, spent the correction rounds on it and failed
  with a misleading "no valid JSON" (#126).
- **Decision:** an error that ends a turn (`turn` flag on the `error` event) is never an answer:
  the step fails with the CLI's message and no correction is requested. Errors classified as
  usage, rate or overload limits (`limit` on the event, optional `resets_at`) put the step into a
  waiting state instead: the run gets the status `limited`, the step stores `wait_until`, and the
  same session is resumed after the reset time (+1 min) or after a backoff (5 min doubling up to
  60 min). After 8 waits the step fails with the limit message. The wait is stored in SQLite and
  survives a daemon restart; waiting time does not count towards `max_duration`.
- **Consequences:** classification is best effort on message texts of the CLIs, which are not a
  stable API; an unknown text fails with the real message, which is the safe direction.

## ADR-029: SCM providers behind an interface

- **Context:** pull requests and issue triggers called the GitHub CLI directly in `workspace` and
  `trigger`. Azure DevOps (M13), PR follow-up (#128) and auto-merge (M14) would have added more
  provider-specific calls in more places.
- **Decision:** `internal/scm` defines a `Provider` (create, read and merge pull requests, list
  issues, comment, the line that closes an issue) and a registry that picks the provider from the
  host of the `origin` remote: `dev.azure.com` and `*.visualstudio.com` are Azure DevOps, every other
  host (and a repository without a parseable remote) is GitHub, whose CLI resolves GitHub Enterprise
  hosts itself – this keeps the earlier behaviour. `scm` in `project.yaml` overrides the
  detection. The GitHub provider keeps using `gh` with the user's login on the host; no
  credentials go to a workspace or container. Issue numbers stay integers (GitHub issues and Azure
  DevOps work items are both numeric).
- **Consequences:** `gh` is only called in `internal/scm`. New providers are a new file in that
  package. An Azure DevOps remote now gets a clear "not supported yet" error until #133.

## ADR-030: Deterministic risk assessment, agents can only raise it

- **Context:** auto-merge (M14) needs to know which changes are harmless. An LLM's opinion alone
  can be steered by the change itself (prompt injection in code or issue text) and is not
  reproducible.
- **Decision:** `internal/risk` assesses a diff with fixed rules (size, files, dependencies,
  migrations, deleted tests, binaries, possible secrets in added lines) and the project's path
  classes (`risk` in `project.yaml`, read from the main repository like the rest of the project
  configuration). Workflows, CI files and `.ade/` are always `critical`. The result
  (`risk.json`: level, score, reasons) is computed by the daemon before gates and for conditions
  (`risk.level`, `risk.score`). A `risk` field in a role's structured artifact can only raise the
  level.
- **Consequences:** the assessment is explainable and the same for the same diff; it is coarse
  and depends on the project maintaining its path classes. Gaming it needs a change of
  `.ade/project.yaml`, which is itself `critical`.

## ADR-031: Project checks as a deterministic gate, run by the daemon

- **Context:** in a factory run only LLM roles reported whether tests passed (`test.json`). A
  tester can report "0 failed" without running everything, and a PR could be red in CI (#130).
  Auto-merge (M14) needs a result nobody can talk into passing.
- **Decision:** `checks` in `project.yaml` (from the main repository) name the quality commands;
  `gate: checks` runs them in the workspace exactly like `setup` commands (container for sandbox
  workspaces, since the commands come from the repository). Passed means exit code 0. The step
  kind is `checks`, not `gate`, so it never counts as the human review that `pull_request` needs.
  The result stores a fingerprint of the workspace's changes; `pull_request` refuses when the
  checks failed or the changes differ from what was checked. The checks run in a goroutine of the
  runner; after a restart they run again.
- **Consequences:** checks need the tools in the sandbox image (`images/ade-dev` for this
  repository). Projects without `checks` skip the step, so templates can contain it. The
  fingerprint covers paths, status and patches; binary content changes without a size change are
  not detected.

## ADR-032: Pull request state by polling the provider

- **Context:** after creating a PR, ADE didn't know whether it was merged, got conflicts or red
  CI (#128). Auto-merge (M14) needs the PR's checks and mergeability.
- **Decision:** the workspace manager polls the PRs it created and that are neither merged nor
  closed every 2 minutes through the SCM provider (`GetPR`), like the triggers poll issues: no
  webhook, ADE isn't reachable from outside. The state (`pr_state`, `pr_mergeable`, `pr_checks`,
  `pr_checked_at`) is stored on the workspace; errors leave it unchanged. A merge at the provider
  sets `merged_at`; `delivery.discard_after_merge` discards the workspace.
- **Consequences:** the state can be up to 2 minutes old ("refresh" reads it right away). Each
  open PR costs one provider call per interval. With `discard_after_merge` the run no longer shows
  the PR state, only that the workspace is gone.

## ADR-033: Auto-merge: the human approves the policy, not each change

- **Context:** with several factory runs a day, approving trivial changes by hand is the
  bottleneck (M14). Guiding principle 3 required a human approval for every merge.
- **Decision:** a project can approve a policy instead: `auto_merge` in `project.yaml` (from the
  main repository). The runner evaluates it at the last human gate before `pull_request`; if every
  condition holds (risk ≤ `max_risk` ≤ `medium` from ADR-030, passed checks for exactly these
  changes from ADR-031, optional review condition, factory list, no workflows/`.ade/`, gate not
  denied before, not switched off or paused), it approves the gate through the approval service
  with `decided_by: policy` and the reasons. After the PR the action step waits for the PR's checks
  (polling, ADR-032) and merges through the provider – never past branch protection or required
  reviews. Anything unexpected (red checks, conflicts, timeout, pause) stops and leaves the PR to a
  human. `auto_merge: false` in `config.yaml` and a pause in the dashboard (stored in a `settings`
  table) switch it off for all projects.
- **Consequences:** principle 3 now reads "a change or the policy that covers it". Every
  automatic decision is traceable on the approval. The quality of auto-merged changes is as good
  as the project's checks, CI and path classes; an agent cannot enable or widen the policy through
  its own diff (`.ade/` is `critical` and read from the main repository).

## ADR-034: Remote access through a second TLS listener

- **Context:** ADE only listened on loopback (ADR-008); other machines, phones and – later – a
  hub/node setup (M16) need to reach it (M15, #139).
- **Decision:** instead of opening `listen` itself, `remote` in `config.yaml` adds a second
  listener that only speaks HTTPS (own certificate or a self-signed CA in `data_dir/tls` for the
  host and `*.host`). Each listener has its own host/origin check: the local one keeps ADR-008
  (localhost, http), the remote one accepts only the host of `remote.public_url` and
  `ws-<id>.<host>` on its port with `https` origins. The daemon secret only counts on the local
  listener; cookies are `Secure` over TLS and the remote listener sends HSTS. Logins on the remote
  listener use the same one-time tickets (`ade start --remote` prints the link), rate-limited per
  IP. HTTP/2 is off on the remote listener so WebSocket upgrades work like locally.
- **Consequences:** the CLI, the hooks of local agents and the local browser keep working
  unchanged over loopback. Remote access needs a DNS name with a wildcard (IDE subdomains). As
  long as there are no user accounts (#140), a remote login has full access.

## ADR-035: User accounts with passkeys, the machine's owner without an account

- **Context:** with the remote listener (ADR-034) several people reach ADE; until then whoever had
  a login link was the owner (#140).
- **Decision:** `internal/account` stores users (role admin, member or viewer), invitations, passkeys
  and browser sessions in SQLite; tokens are 256-bit random values of which only the SHA-256 is
  stored. Login is **passkeys only** (WebAuthn via `go-webauthn`, discoverable credentials, user
  verification required, attestation not checked) – no passwords. Passkeys are bound to the RP ID
  of the remote listener's host, so the passkey routes only exist there. New users get a
  single-use invitation link (7 days) from an admin or `ade user add`. Every authenticated request
  carries a principal: a user, or – locally with the daemon secret or an `ade start` ticket – the
  machine's owner, who counts as admin. On the remote listener ticket logins only work until the
  first user exists. OIDC follows separately.
- **Consequences:** a user who loses all passkeys needs a new invitation from an admin (or the owner
  via the CLI). IDE sessions opened from an account session don't end with its logout (they expire on
  their own). Permissions per project follow in #141.

## ADR-036: Permissions per project from one route table

- **Context:** with user accounts (ADR-035) every user could see and control everything (#141).
- **Decision:** project memberships (`project_members`: maintainer, developer, viewer) and a global
  cap (users with the role viewer only read). Every route behind `requireAuth` has an entry in one
  table with the needed permission (`login` < `read` < `work` < `maintain`; `admin` for daemon-wide
  actions) and a scope function that finds the project from the path. `requireAuth` looks the
  entry up by the mux pattern before calling the handler; a missing entry is a 500 and a failing
  test, so a new route can't be forgotten. Creating an agent or run checks the project from the
  body in the handler; deciding a gate needs `maintain`, other approvals `work`. Lists are
  filtered, projects a user can't see answer 404. The owner and admins have every permission.
  Workspaces, sessions and runs record `created_by`, approvals `decided_by` (`user:<name>`).
- **Consequences:** one place to review permissions. Lists with a limit are filtered after the
  query, so a user can see fewer entries than the limit. A four-eyes rule for gates is not part of
  this decision yet.

## ADR-037: API tokens and remote CLI contexts

- **Context:** the CLI and scripts on other machines need API access without a browser (#143).
- **Decision:** personal API tokens (`ade_pat_` + 256 bits, SHA-256 stored, name, expiry, scope
  `read` or `write`) belong to a user and act with the user's permissions; `read` tokens only pass
  GET routes with at most the read permission. Tokens are created in a browser session only.
  `ade login <url>` uses a device flow: the CLI gets a device code (its secret for polling) and a
  short user code, the user confirms the user code on `/cli-login` in a signed-in browser, the CLI
  receives a 90-day write token once. The CLI stores contexts (URL, token, optional CA) in
  `credentials.yaml` (0600) and uses the active one for API commands; commands that manage the
  local daemon always use the local listener with the daemon secret.
- **Consequences:** no passwords in the CLI; a leaked token is limited by scope, expiry and
  revocation. The owner of the machine has no tokens (the daemon secret works locally).

## ADR-038: Credentials per user and project, encrypted at rest

- **Context:** in a team the host's provider keys paid for every agent, and costs could not be
  attributed (#142).
- **Decision:**
  1. Users and project maintainers store provider credentials (`anthropic`: API key or
     `claude setup-token`; `openai`) in the dashboard. The daemon encrypts them with AES-256-GCM;
     the keys are in `data_dir/credentials.key` (0600, refused if readable by others). Owner and
     name are the additional data, so a ciphertext can't be moved to another owner. The API is
     write-only: it returns names, dates and the last four characters.
  2. A session uses the credential of the user who started it (`sessions.created_by`; factory
     roles inherit the run's), else the project's, else the host's from `config.yaml`. Users only
     get the host's with `remote.share_host_credentials`; the machine's owner and triggers always
     do.
  3. The egress proxy is per workspace, so its policy carries the credentials of the user whose
     agent works there: the running agent (not a terminal, like the usage attribution), else the
     latest session. A session start pushes a changed policy at once.
  4. `ade credentials rotate-key` (or `POST /api/credentials/rotate-key`, admins) adds a new key,
     re-encrypts every row, then drops the old key; every row names its key, so an interrupted
     rotation loses nothing.
- **Consequences:** losing `credentials.key` makes stored credentials unreadable (they have to
  be set again); a backup of `data_dir` contains both. A resumed session keeps the credentials of
  the user who started it. SCM tokens and per-user budgets follow in separate steps of #142.

## ADR-039: A release for every merge with CHANGELOG entries

- **Context:** with ADR-024 a release needed a version heading the maintainer asked for; new
  features piled up under `[Unreleased]` and only reached users who built from source. The
  maintainer wants releases as soon as features land, together with the self-update (#125, #172).
- **Decision:** `auto-release.yml` runs on every push to `main` that changes `CHANGELOG.md`. If
  `[Unreleased]` has entries, `scripts/changelog-release.sh` computes the next version (major for
  `Removed`/`BREAKING`, minor before 1.0.0; minor for `Added`; patch otherwise), rewrites the
  CHANGELOG (empty `[Unreleased]`, dated heading, compare links) and the workflow commits it to
  `main` with `GITHUB_TOKEN`; then the ADR-024 path tags it and calls `release.yml`. Only the run
  for the newest commit on `main` cuts a version (runs are serialized). `[skip release]` in the
  commit message or the `no-release` label on the pull request skip it. Hand-written version
  headings keep working (pre-releases).
- **Consequences:** contributors and agents only write `[Unreleased]` entries. Every feature merge
  publishes binaries and images; `main` gets bot commits `chore(release): vX.Y.Z`, so local
  branches need a pull before the next PR. The version number follows the CHANGELOG headings, so
  a wrong section heading (e.g. a fix under `Added`) gives a minor instead of a patch.

## ADR-040: Self-update from GitHub releases

- **Context:** updating meant downloading the release, replacing `~/.local/bin/ade` and
  restarting by hand; users missed new releases, and since ADR-039 releases come with every
  feature merge (#125).
- **Decision:** the daemon asks the GitHub API for the latest release at start and every 6 hours
  (no credentials, no user data, `If-None-Match`; `update.check: false` turns every request off,
  development builds never ask). `POST /api/update` (owner and admins) or `ade update` download
  `ade_linux_<arch>.tar.gz` and `checksums.txt` of exactly that release over HTTPS, verify the
  SHA-256 and, if `gh` is logged in, the build provenance (`gh attestation verify`; a failed
  verification aborts, without gh only the checksum counts and the dashboard says so). The new
  binary is unpacked next to the running one, must print the expected version, and replaces it
  with `rename`; the old one stays as `ade.previous` (`ade update --rollback`). The daemon then
  restarts: as a service with `systemctl --user --no-block restart ade.service`, otherwise through
  a detached `ade restart` of the new binary. Development builds (`dev`, `git describe` output,
  `-dirty`) never update themselves.
- **Consequences:** the daemon writes its own binary, so its directory must be writable by the
  user (the default `~/.local/bin` is); otherwise the dashboard explains why the update is not
  offered. Running sessions and runs become `interrupted` by the restart, as with `ade restart`.
  The GitHub release and its checksums are the root of trust; the attestation check adds a second
  one when gh is available.

## ADR-041: Budgets per user, approved only by admins

- **Context:** budgets were per session and per project and month. In a team one person's agents
  could use up a project's budget, and costs could not be attributed to people (#142).
- **Decision:** every usage entry stores the name of the user who started the session
  (`usage.user_name`, from `sessions.created_by`; factory roles inherit the run's creator; the
  migration fills it for existing entries). Admins set a daily and a monthly budget per user
  (`users.daily_budget_usd`, `users.monthly_budget_usd`; `PATCH /api/users/{id}`,
  `ade user budget`), counted over all projects in UTC days and months. The agent manager checks
  them like the project's monthly budget, after each turn and before a start, reading the user
  each time. When one is exceeded the session pauses with an approval of scope `user_daily` or
  `user_monthly`; approving it raises an allowance on that session by a tenth of the budget (at
  least 1 $), stored like `monthly_allow_usd`. Only admins may decide these approvals (the
  developer of the project could otherwise approve their own overspending). `GET /api/me/usage`
  shows a user's own costs; `GET /api/usage` adds the monthly costs per user for admins. Budgets
  live in the database, not in `config.yaml`, because they belong to accounts.
- **Consequences:** the owner, the daemon and triggers have no user budget (their usage has an
  empty user name); project budgets still apply to them. An approved allowance stays on the
  session: in the next day or month that session may spend up to the allowance instead of the
  budget. Like all budgets, the check comes after a turn, so a turn can overshoot.

## ADR-042: Pushes and pull requests with the acting user's SCM token

- **Context:** pushes, pull requests and merges used the host's `gh` login and git credentials,
  so in a team every PR came from the machine's owner (#142).
- **Decision:** the credential store (ADR-038) also holds `github` (GitHub token) and `azure`
  (Azure DevOps PAT) per user and project. A delivery resolves the token of the acting user: the
  user who clicks *Create PR*, the run's creator for a factory's `pull_request` step and for
  auto-merges; then the project's. The token goes into the provider calls through the context
  (`scm.WithToken`): `gh` gets `GH_TOKEN`/`GH_ENTERPRISE_TOKEN`, the Azure REST client uses it
  instead of `scm.azure.token`. git pushes to the HTTPS URL of the remote (SSH remotes are
  rewritten to HTTPS on the same host; plain HTTP and local paths are refused) with
  `credential.helper=` followed by an inline helper that prints the token from an environment
  variable, so the user's own helpers neither answer nor store it. Without a token a user's
  write (push, PR, merge) fails with a hint, unless `remote.share_host_credentials`; the owner,
  triggers and reads (PR state polling, with the workspace creator's token if there is one) use
  the host's login.
- **Consequences:** teams without tokens that relied on the host's `gh` login have to set tokens
  or turn on `remote.share_host_credentials`. Pushing to the URL instead of the remote leaves the
  main repository's remote-tracking branches unchanged. Issue triggers (listing issues,
  comments) keep using the host's login.

## ADR-043: Audit log from the API layer

- **Context:** with several users and automatic merges it must be traceable who did what (#144).
- **Decision:** an append-only table `audit_log` (time, actor kind and name, action, object,
  project, details JSON, IP), without foreign keys so entries outlive what they name. The API
  records the routes in `auditRoutes` once their handler answered with 2xx, with the principal
  as actor (user, token, owner), the client IP and the project resolved before the handler;
  handlers add details (`auditNote`), never request bodies, so no secret can end up there.
  Logins are recorded in their handlers (also failed ones). Approval decisions are recorded by
  the approval service, so those of the auto-merge policy are included; the request's actor
  reaches it through the context. Auto-merges are recorded by the factory with the policy as
  actor. `GET /api/audit` shows everything to admins and a project's entries to its maintainers,
  `format=jsonl` exports. A daily cleanup deletes entries older than `audit.retention` (1 year).
- **Consequences:** a new security-relevant route needs an entry in `auditRoutes` (a test checks
  that every entry names an existing route, not the reverse). Changes to `.ade/project.yaml` are
  not detected (they come with the repository's history).

## ADR-044: OIDC login next to passkeys

- **Context:** teams want to log in with their organization's identity provider instead of
  registering passkeys (#140, #165).
- **Decision:** optional `auth.oidc` (issuer, client ID, client secret reference) adds
  "Sign in with …" on the remote listener. ADE runs the authorization code flow with PKCE,
  state and nonce (`coreos/go-oidc` + `golang.org/x/oauth2`, Apache-2.0/BSD-3). The state is
  kept in memory for 10 minutes, used once and bound to the browser by a `SameSite=Lax` cookie
  (the provider returns with a cross-site GET). The ID token is verified against the provider's
  JWKS. Users are matched by `issuer|sub` (`users.oidc_subject`); an admin can prepare an account
  with an e-mail address, which links at the first login with that verified address; with
  `auto_create` (member or viewer, never admin) ADE creates the user. `allowed_domains` and
  `allowed_groups` restrict logins. The login then gets the same persistent session as a passkey
  login.
- **Consequences:** the provider is discovered at the first login, so an unreachable provider
  only breaks the OIDC button. Passwords stay out; passkeys keep working next to OIDC. A user
  removed at the provider keeps an existing ADE session until it expires or an admin disables
  the account.

## ADR-045: Users execute only in the sandbox

- **Context:** without a sandbox, agents, terminals, the IDE and workspace setup run as ADE's own
  user. With user accounts every developer could do that and read `data_dir`: every user's
  credentials, the database, and so admin rights (found in the review #145, #182).
- **Decision:** users who aren't admins may only execute in sandbox workspaces. The API refuses
  for them (403) creating a workspace without sandbox, starting agents and runs or the IDE in
  one, terminal and input to its sessions, feedback, and allowing tool calls of agents on the
  host (denying stays possible). New workspaces and runs of such users default to the sandbox.
  The owner and admins are trusted with the host. `remote.users_without_sandbox: true` lifts the
  rule for teams that trust each other with the host.
- **Consequences:** a team server needs a working container runtime for its users. Existing host
  workspaces stay readable for users (diffs, sessions), but they can't run anything in them.

## ADR-046: Resolving merge conflicts by an agent, base branch through a bundle

- **Context:** pull requests of ADE get conflicts when the base branch moves on; ADE had no way
  to fix them (#128). Workspaces have no remote to the main repository (ADR-005), and for
  sandbox workspaces git runs in the container, where the main repository isn't mounted.
- **Decision:** "Resolve conflicts" fetches the base branch – from the project's remote if
  there is one (with the user's SCM token for reading, ADR-042), else the local branch – into a
  private ref `refs/ade/base/<id>` of the main repository (an ade/ ref like the delivery steps of
  ADR-013), writes it as a git **bundle** into the workspace's `.git` directory, and fetches the
  bundle through the worktree (in the container, without hooks); the ref and the bundle are
  removed again. The merge runs in the workspace; without conflicts it is committed and
  delivered (collect, and push for a PR). With conflicts an agent session (role `resolve`, the
  workspace's last adapter and model) gets the files and the instruction; when its turn ends ADE
  checks for unmerged files and conflict markers, concludes the merge if needed, collects and
  pushes. While a merge is in progress `collect` refuses, so no WIP commit takes conflict markers
  as resolved.
- **Consequences:** the merged commit has the base as second parent (a merge, no rebase), so the
  PR's history stays intact. Fetching the remote base writes a temporary ref into the main
  repository. Automatic resolution (`on_conflict: resolve`) and `wait_for_merge` are left for
  later.

## ADR-047: Hub and nodes from one binary, outbound mTLS connection

- **Context:** everything runs in one daemon on one machine; workspaces, containers, agent CLIs
  and IDEs compete for its resources, and other machines can't take over work (M16, #146).
- **Decision:** `ade serve --role all|hub|node` (default `all`, today's behaviour). The hub keeps
  API, dashboard, accounts, projects, factory runner, triggers, approvals, scheduling, the store
  of record and credentials; nodes run workspaces, sandboxes with their egress proxies, agent
  processes, IDE servers and repository mirrors, with a small local store. The node-side modules
  (`workspace`, `agent`, `sandbox`, `ide`) are used by the hub through interfaces with a local
  (in-process) and a remote implementation; `--role all` is "hub + local node". Each node dials
  the hub (`wss://…/node/connect`, outbound only, behind NAT) with an mTLS client certificate from
  enrollment and keeps one multiplexed connection: control (heartbeat, capabilities), versioned
  JSON RPCs, and byte streams for events, terminals and IDEs with flow control. Credentials stay
  encrypted on the hub and go to a node only for the sessions placed on it, in memory. A node
  offline makes its runs wait; buffered events are replayed on reconnect. Details:
  [multi-host.md](multi-host.md).
- **Consequences:** the in-process calls become an API between hub and node, so they need
  versioning and must tolerate the node being offline. A workspace stays on its node for its
  life. Projects that only exist as a local path on the hub only run on the hub's local node;
  other nodes need a remote to mirror. A compromised node sees the code and the credentials of
  the sessions placed on it.

## ADR-048: Node listener on its own port, token pins the hub's key

- **Context:** #147 implements enrollment and the node connection of ADR-047. The remote listener
  serves browsers; asking them for client certificates can bring up certificate selection
  dialogs, and a node mustn't trust a hub it reached over an untrusted network.
- **Decision:** nodes connect to a separate listener (`hub.listen`, e.g. `:7444`) with the remote
  listener's certificate and `VerifyClientCertIfGiven` against the node CA: `POST /node/enroll`
  needs no certificate (the one-time token authenticates), `GET /node/connect` needs a verified one
  whose serial is the node's current one. Enrollment tokens are `ade_node_<secret>.<pin>`; the pin
  (SHA-256 of the hub certificate's public key) lets the node verify the hub before sending the
  secret and on every later connection (a publicly valid certificate for the hub's name is accepted
  as well) – no trust on first use. The connection carries JSON control messages (hello with
  capabilities, welcome, heartbeats) for now.
- **Consequences:** one more port to open on the hub (only towards the nodes). Replacing the hub's
  key (not its certificate) needs a re-enrollment of nodes with a self-signed certificate;
  certificate renewal of nodes over the connection is still to do.

## ADR-049: Hub ↔ node: RPCs on the control connection, one connection per byte stream

- **Context:** ADR-047 left open how RPCs and byte streams (events, terminals, IDEs) share the
  node connection: a multiplexer (`yamux`, MPL-2.0; HTTP/2 streams) or something simpler (#148).
- **Decision:** RPCs are JSON `call`/`result` messages with IDs on the existing control WebSocket
  (they are small; many run at once; errors keep their `apperr` kind; the deadline travels with the
  call). For a byte stream the hub sends `stream {id, kind}`, and the node dials a new WebSocket to
  `/node/stream?id=…` with its client certificate; the hub hands that connection to the waiting
  caller as a `net.Conn`. Only the node the stream was requested from can take it.
- **Consequences:** no multiplexer to write or depend on; each stream has its own TCP flow
  control, so a busy IDE or terminal can't stall calls or events. Opening a stream costs a TLS
  handshake (milliseconds), fine for sessions, terminals and IDEs that live for minutes. Nodes keep
  dialing outwards only.

