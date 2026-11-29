# User guide

This guide takes you from installation to the first merged agent result, and then through
everything ADE offers day to day: sandbox and network, approvals, costs, factories and
triggers. All options are listed in the [configuration reference](configuration.md).

- [1. Installation](#1-installation)
- [2. First agent](#2-first-agent)
- [3. Workspaces and review](#3-workspaces-and-review)
- [4. Sandbox and network](#4-sandbox-and-network)
- [5. Approvals](#5-approvals)
- [6. Costs and budgets](#6-costs-and-budgets)
- [7. Factories and triggers](#7-factories-and-triggers)
- [8. Troubleshooting](#8-troubleshooting)

## 1. Installation

### Requirements

| Tool | Needed for | Check |
|---|---|---|
| Windows 11 with WSL2 (Ubuntu or Debian) | ADE runs in WSL, the dashboard in the Windows browser. Any Linux works as well. | `wsl --status` |
| git ≥ 2.38 | Workspaces, diff and merge (`git merge-tree --write-tree`) | `git --version` |
| [Claude Code](https://docs.claude.com/claude-code) and/or [Codex CLI](https://github.com/openai/codex) | Adapters `claude` and `codex` (locally; in the sandbox they come with the image) | `claude --version` |
| Docker Engine in WSL, Docker Desktop with WSL integration, rootless Docker or Podman | Sandbox. Without it agents only run locally. | `docker info` |
| [GitHub CLI](https://cli.github.com/), logged in with `gh auth login` | **Create PR**, factory pull requests and issue triggers | `gh auth status` |

Keep your repositories on the Linux file system (`~/git/…`). Under `/mnt/c` every file access
crosses the 9P boundary and is orders of magnitude slower.

### Install

```sh
curl -fsSL https://raw.githubusercontent.com/DavidW475/ade/main/install.sh | sh
ade version
```

The script downloads the binary of the latest release for your architecture (amd64 or arm64),
verifies it against `checksums.txt`, installs it to `~/.local/bin` and warns about missing
requirements. Options (as environment variables in front of `sh`):

- `ADE_VERSION=v1.0.0` installs a specific version.
- `ADE_INSTALL_DIR=/path` installs somewhere else.
- `sh -s -- --service` also sets ADE up as a background service (see below).

If `~/.local/bin` is not in your `PATH` yet (Ubuntu adds it after the next login), run
`export PATH="$HOME/.local/bin:$PATH"` or add it to `~/.bashrc`.

Every release is signed with a build provenance attestation; to check a downloaded archive:
`gh attestation verify ade_linux_amd64.tar.gz --repo DavidW475/ade`.

### Starting and stopping the daemon

`ade start` starts the daemon in the background if it is not running and opens the dashboard
in the Windows browser. The login link in the browser is valid once for two minutes; with
`ade start --no-browser` ADE prints it instead. Calling `ade start` again opens a new login.

To run ADE as a **systemd user service** that starts with WSL, enable systemd in WSL
(`[boot]` with `systemd=true` in `/etc/wsl.conf`, then `wsl --shutdown` in Windows) and run:

```sh
ade install-service                  # create ~/.config/systemd/user/ade.service and start it
sudo loginctl enable-linger "$USER"  # keep it running without an open WSL shell
```

The unit copies your current `PATH` (git, docker, gh, claude); run `ade install-service` again
after updating ADE or installing new tools. `ade uninstall-service` removes it.

Stopping and restarting (for example after changing `config.yaml`):

```sh
ade stop      # stops the service or the background process and waits until it has ended
ade restart   # stop, then start again (without opening the browser)
```

Both find the daemon of the configuration themselves: the systemd service if it runs as one,
otherwise the background process from `daemon.lock`. A daemon in the foreground (`ade serve`)
stops with Ctrl+C.

When the daemon stops, running agents become `interrupted` and sandbox containers stop; files
stay in the workspaces. Sessions can be resumed after the restart.

### Access from other machines

By default ADE only listens on `127.0.0.1`. To open the dashboard from another PC, a laptop or
a phone in your network, add a second listener with TLS to `config.yaml`:

```yaml
remote:
  listen: 0.0.0.0:7443
  public_url: https://ade.example.lan:7443
  tls:
    self_signed: true        # or cert_file / key_file of your own certificate
```

- The host name must resolve to the machine on the other devices, and so must `*.ade.example.lan`
  (IDE subdomains) – e.g. a wildcard entry in your router's DNS or the hosts file.
- With `self_signed`, import `<data_dir>/tls/ca.crt` as a trusted CA on the other devices.
- Log in on the other machine with a one-time link: run `ade start --remote` on the ADE machine and
  open the printed link there (valid once, for 2 minutes).
- The remote listener only speaks HTTPS, accepts only the public host, never the daemon secret,
  and limits failed logins.

### User accounts

With the remote listener, several people can use ADE with their own accounts. They sign in with
a **passkey** (Windows Hello, Touch ID, a phone or a security key – no passwords):

```sh
ade user add --admin alice      # prints a one-time link to register alice's passkey
ade user add bob                # member; --viewer for read-only
ade user invite alice           # new link, e.g. for another device
ade user disable bob            # ends all of bob's sessions
ade user list
```

Open the link on the user's device (valid once, for 7 days) and create the passkey; the browser is
then signed in. As soon as the first user exists, the remote listener only accepts passkey logins
(`ade start --remote` links stop working); locally `ade start` keeps signing you in as the owner of
the machine. Admins manage users on the **Users** page; everyone sees their passkeys and sessions on
the **Account** page (top right) and can sign out everywhere. Sessions last 30 days.

**Roles:** admins (and you as the machine's owner) see and do everything. Other users only see
projects they are members of – add them on the project page under **Members** with a role:

| Project role | May |
|---|---|
| viewer | see the project, workspaces, diffs, sessions, runs |
| developer | additionally create workspaces, start agents and runs, use terminal and IDE, answer tool and network approvals |
| maintainer | additionally merge, create PRs, discard workspaces, approve factory gates, pause triggers, manage members |

**Single sign-on:** with `auth.oidc` in `config.yaml` (Entra ID, Google, Keycloak, …) the login
page also offers **Sign in with …**. Prepare accounts with `ade user add --email alice@example.com
alice` (linked at the first login), or let ADE create them with `auto_create: member`;
`allowed_domains` and `allowed_groups` restrict who may log in:

```yaml
auth:
  oidc:
    name: Microsoft
    issuer: https://login.microsoftonline.com/<tenant>/v2.0
    client_id: 00000000-0000-0000-0000-000000000000
    client_secret: file:~/.config/ade/oidc.secret
    allowed_domains: [example.com]
    auto_create: member
```

A user with the global role `viewer` can only read, whatever their project role. With
`approvals: { require_other_user: true }` in `.ade/project.yaml` a run's gates need a second
person: whoever started the run can't approve them (admins can, with a confirmation that is
logged). Workspaces,
sessions and runs show who started them.

### Running ADE for a team

Checklist before other people use your ADE (threat model: [threat-model.md](threat-model.md#7-review-m15-remote-and-multi-user-operation)):

- [ ] **Remote listener with a real certificate** (`remote.tls.cert_file`) or the self-signed CA
      distributed to every machine; `public_url` is a name only your network resolves.
- [ ] **Accounts:** every person has their own user (`ade user add`, or OIDC with
      `allowed_domains`/`allowed_groups`); `auto_create` only `member` or `viewer`; few admins.
- [ ] **Sandbox for everything users run.** Without one, an agent, terminal or IDE runs as the
      daemon user and can read `data_dir` – all credentials. ADE therefore lets users who aren't
      admins work only in sandbox workspaces; keep `remote.users_without_sandbox` off and make sure
      Docker or Podman works on the host (`docker info`; the sandbox switch in the dashboard says
      whether ADE reaches it).
- [ ] **Credentials per person:** own provider keys and SCM tokens (Account page) or project keys;
      leave `remote.share_host_credentials` off.
- [ ] **Least privilege in projects:** `viewer` for reading, `developer` for working, `maintainer`
      only for those who deliver; `approvals.require_other_user: true` where changes need a second
      person; auto-merge only with `require.ci` and branch protection at the provider.
- [ ] **Budgets:** per user (`ade user budget`) and per project (`budget.monthly_usd`).
- [ ] **Watch the audit log** (Audit page; export with `GET /api/audit?format=jsonl`) and keep
      `data_dir` (database, `credentials.key`) out of shared backups.
- [ ] **Updates:** leave `update.check` on; releases fix security issues.
- [ ] **Leaving people:** disable the account (`ade user disable`): sessions, tokens, IDE sessions
      and open terminals end within seconds; remove their project credentials.

### Nodes (multi-host, preview)

A second machine can join your ADE as a **node** ([multi-host.md](multi-host.md)). So far nodes
connect and report what they offer; running workspaces and agents on them comes next (M16).

```sh
# on the hub (needs remote): hub: { listen: 0.0.0.0:7444 } in config.yaml, then
ade node token --name gpu-box          # prints the command for the node (valid once, 15 min)
# on the new machine
ade node enroll https://ade.example.lan:7444 --token ade_node_…
ade serve --role node                  # or: ade install-service --role node
# on the hub
ade node list                          # state, online, CPUs, container runtime, labels
ade node drain gpu-box                 # no new work;  ade node revoke gpu-box: lock it out
```

The same works on the **Nodes** page (top bar, admins): **Add a node** shows the command for the
new machine, the list shows every node online or offline with its labels, CPUs, memory, free
disk, container runtime, agent CLIs and load, with warnings (little disk space, no container
runtime, certificate about to expire), and **drain** / **revoke**.

The node only connects outwards (no open port), checks the hub against the key in the token and
authenticates with a client certificate from the hub. `node.labels` and `node.max_sessions` in
the node's `config.yaml` are reported to the hub.

### Audit log

**Audit** (top bar, admins) lists who did what: logins and failed logins, users, members, API
tokens, credentials (only names, never values), projects, deliveries (merge, pull request,
discard), approvals – also those of the auto-merge policy –, network exceptions, started agents
and runs. Maintainers open their project's log from the *Members* panel. Filter by user or action
(`workspace.` matches every workspace action) and export as JSON lines. Entries are kept for a year
(`audit.retention` in `config.yaml`).

### The CLI on another machine

`ade` can also talk to a remote ADE instead of the local daemon:

```sh
ade login https://ade.example.lan:7443 --ca ca.crt   # --ca only for a self-signed remote listener
# open the shown page in a browser where you're signed in, confirm the code
ade run feature --task "…"     # now goes to the remote ADE, with your permissions
ade context list               # * marks the active one
ade context use local          # back to the local daemon (ADE_CONTEXT=… for one command)
ade logout                     # forget the token (revoke it on the Account page)
```

The token (90 days) is stored in `~/.config/ade/credentials.yaml` (mode 600). For scripts and CI,
create tokens on the **Account** page (`read` only reads, `write` has your permissions) and send
them as `Authorization: Bearer ade_pat_…`. `ade start`, `stop`, `restart` and the service
commands always mean the local daemon.

### Your own credentials

With user accounts, everybody's agents use **their own** provider keys: set them on the
**Account** page under *Credentials* (Anthropic API key or `claude setup-token`, OpenAI key).
Maintainers can set a key for the whole project in the project's *Members* panel; it applies to
everybody without an own key. The keys in `config.yaml` (`providers`) are only used for the
machine's owner and for triggers, unless `remote.share_host_credentials: true`.

The same goes for **pushes, pull requests and merges**: set a GitHub token (classic with `repo`,
or fine-grained with *Contents* and *Pull requests* read & write) or an Azure DevOps personal
access token (*Code* read & write) under *Credentials*, or a maintainer sets one for the project.
Then the pull requests you create, and those of the runs you start (including auto-merges), come
from your account. ADE pushes over HTTPS with the token (an SSH remote is pushed to the same
host over HTTPS; the token never touches the disk). Without a token a user's delivery fails with a
hint, unless `remote.share_host_credentials: true`; the owner and triggers keep using the host's
`gh` login and git credentials. Reading the pull request's state falls back to the host's login.

ADE stores the
keys encrypted (key file `data_dir/credentials.key`; `ade credentials rotate-key` replaces it) and
never shows them again.

### Updating

The daemon looks for new releases at start and every 6 hours. When one is available, the
dashboard shows **Update available** in the header: the dialog names both versions, links the
release notes and says how many agents are running (they become *interrupted* and can be resumed).
**Update** downloads the release, verifies its checksum (and its build provenance if `gh` is
logged in), replaces the binary and restarts the daemon; the dashboard reloads by itself. Only the
owner and admins can start it.

On the command line:

```sh
ade update --check     # only look for a new release
ade update             # update and restart (asks first; --yes skips the question)
ade update --rollback  # back to the previous binary (ade.previous) and restart
```

The database is migrated automatically on start. Builds from source (`make build`) never update
themselves; `update.check: false` in `config.yaml` disables the check and the update. Without the
self-update: run the install script again (or download the new archive), then `ade restart`.

## 2. First agent

### Credentials

Agents need access to a model. You have two options:

- **The CLI's own login** (e.g. `claude` logged in with your subscription). Works locally
  without any configuration. In the sandbox the container has its own login state, see
  [sandbox.md](sandbox.md#4-secrets).
- **A Claude subscription token** (Pro/Max), recommended for the sandbox. Create it with
  `claude setup-token` and store it in a file only you can read:

  ```sh
  install -m 600 /dev/null ~/.config/ade/secrets/claude-oauth-token
  nano ~/.config/ade/secrets/claude-oauth-token   # paste the token (sk-ant-oat01-…)
  ```

  ```yaml
  providers:
    anthropic: { oauth_token: file:~/.config/ade/secrets/claude-oauth-token }
  ```

  In the sandbox the egress proxy inserts the token, the agent only sees a placeholder; locally
  ADE passes it to Claude Code. The token is valid for about a year; revoke it in your Claude
  account settings if it leaks.
- **An API key** in `~/.config/ade/config.yaml`, as a reference to an environment variable or
  a file (`file:…`, like the token above):

  ```yaml
  providers:
    anthropic: { api_key: env:ANTHROPIC_API_KEY }
    openai:    { api_key: env:OPENAI_API_KEY }
  ```

  In the sandbox the egress proxy injects the key, so the agent never sees it, and counts the
  tokens. The variable must be set in the daemon's environment. The service only takes `PATH`
  from your shell; put other variables into `~/.config/environment.d/ade.conf`
  (`ANTHROPIC_API_KEY=…`) and restart it.

### MCP servers (optional)

Claude Code agents can use remote MCP servers from `config.yaml`, for example GitHub:

```sh
install -m 600 /dev/null ~/.config/ade/secrets/github-mcp-token
nano ~/.config/ade/secrets/github-mcp-token   # fine-grained token, read-only
```

```yaml
mcp:
  github:
    url: https://api.githubcopilot.com/mcp/
    token: file:~/.config/ade/secrets/github-mcp-token
    headers: { X-MCP-Readonly: "true" }
```

With `X-MCP-Readonly` the GitHub server exposes only read-only tools; `X-MCP-Toolsets: "repos,issues"`
limits the toolsets. In the sandbox the proxy enforces `headers`; locally an agent could still call
the server directly, so keep using a read-only token as the real boundary.

After `ade restart` new agents see the tools as `mcp__github__…`. In the sandbox the container
only knows `http://proxy:8080/m/github`; the egress proxy inserts the token. Use a **read-only**
token: agents do not push or write to GitHub themselves, the daemon does that after your review.
MCP calls go through the approvals like every other tool; in the sandbox everything is allowed by
default, so restrict them per project if needed, e.g.
`approvals: { sandbox: { allow: ["*"], ask: ["mcp__github__create_*", "mcp__github__update_*"] } }`.

### Register a project

```sh
ade start
ade project add ~/git/my-repo
```

Or use **Add project** in the dashboard. ADE never changes your repository except for fetching
agent branches (`ade/<id>`) and the merge you trigger. Optional project settings go into
`.ade/project.yaml` in the repository, e.g. setup commands that run in every new workspace:

```yaml
setup:
  - npm ci
```

### Start an agent

1. Open the project in the dashboard and click **Start agent**.
2. Enter the task, choose the adapter (`claude`, `codex` or `pty` for an interactive terminal)
   and optionally a model, a permission mode and a cost budget.
3. Leave **Sandbox** on if Docker is available. The first sandbox workspace pulls the image
   `ghcr.io/davidw475/ade-agent-base` (about 1.5 GB).

ADE creates a workspace (a local clone on branch `ade/<id>`), runs the setup commands and starts
the agent. The **timeline** shows messages, tool calls with their results, and the costs. You can
send follow-up instructions while the agent waits (`idle`), stop it, or open the workspace in
the browser IDE (**Open IDE**, openvscode-server; the first start downloads it).

## 3. Workspaces and review

When the agent finishes its turn, ADE commits open changes in the workspace and fetches the
branch `ade/<id>` into your repository. The workspace page shows the **diff** against the
commit the workspace started from. Changes to `.github/workflows/`, `.github/actions/` and
`.ade/` are highlighted, because they affect CI secrets and ADE itself.

Then decide:

| Action | What happens |
|---|---|
| **Merge** | Merge commit into the base branch of your repository. With conflicts nothing changes. |
| **Create PR** | Push of `ade/<id>` to `origin` with your git credentials, then the pull request at the provider (GitHub: `gh pr create`, Azure DevOps: REST API). Later pushes update the PR. |
| **Feedback** | A new session in the same workspace implements your comment; its result is another commit on the branch. |
| **Discard** | Stops the sessions and removes workspace, branch `ade/<id>`, container and data. A pushed branch and its PR stay. |

After "Create PR" ADE polls the pull request every two minutes at the provider and shows its
state on the workspace, the project page and the run: **open**, **conflicts**, **checks
failing**, **checks running**, **merged** or **closed** ("refresh" checks right away). A merged PR
marks the workspace as delivered; with `delivery: { discard_after_merge: true }` in
`.ade/project.yaml` ADE discards it then.

**Resolve conflicts:** when a pull request has conflicts (or "Merge" reports some), the button
**Resolve conflicts** merges the current base branch into the workspace – from `origin` if the
project has a remote, else from your repository. Without conflicts the result is delivered right
away. With conflicts an agent session gets the list of files and the instruction to resolve them,
run the tests and conclude the merge; when its turn is over, ADE checks that no conflict markers
are left, collects the branch and pushes the pull request again. If something is left, the
session's timeline says what – tell the agent, or fix it in the IDE and press the button again.
The same button is on a factory run whose pull request has conflicts.

### Auto-merge

With an `auto_merge` policy in `.ade/project.yaml` (see [factory.md](factory.md#3-execution)),
factory runs whose changes are low-risk, whose checks passed and whose PR checks are green are
merged without you. The project page shows the policy and a **Pause auto-merge** button (applies
to all projects; `auto_merge: false` in `config.yaml` switches it off for good). The page
**Auto-merged** lists every gate the policy approved with its risk, the reasons, the result
(merged, stopped and why, waiting) and whether the merge commit was reverted on the base branch
since, plus a summary of the period.

Merge and PR wait until no agent is working in the workspace. Agents themselves never push:
publishing is always a step of the daemon that you trigger.

A workspace can hold several sessions one after another (one agent at a time) plus terminals.
**Terminal** opens a shell in the workspace (in the container for sandbox workspaces).

### GitHub and Azure DevOps

ADE recognizes the provider from the `origin` remote of the project repository:

- **GitHub** (`github.com` and every other host): ADE uses the GitHub CLI with your login
  (`gh auth login`), also for GitHub Enterprise.
- **Azure DevOps** (`dev.azure.com`, `*.visualstudio.com`): ADE uses the REST API with a personal
  access token. Create one under *User settings → Personal access tokens* with the scopes
  **Code (read & write)** and **Work items (read & write)**, store it in a file only you can read
  and reference it in `config.yaml`:

  ```sh
  install -m 600 /dev/null ~/.config/ade/azure.pat && $EDITOR ~/.config/ade/azure.pat
  ```

  ```yaml
  scm:
    azure:
      token: file:~/.config/ade/azure.pat
  ```

  The push itself uses your git credentials as for GitHub (e.g. the Git Credential Manager).
  The token stays in the daemon and never reaches a workspace or container. Azure DevOps limits
  PR descriptions to 4000 characters; ADE shortens longer ones. An issue that the run closes is
  linked to the PR as a work item (`Fixes #<id>`).

For an own host (GitHub Enterprise with a custom domain, Azure DevOps Server) set the provider in
`.ade/project.yaml`: `scm: { provider: azure, host: tfs.example.com }`.

## 4. Sandbox and network

With the sandbox, each workspace gets its own container that only sees its workspace
(`/workspace`), runs without capabilities and with resource limits, and reaches the internet
only through its own **egress proxy**. Internal targets (loopback, private networks, the host,
other containers) are always blocked. Details: [sandbox.md](sandbox.md).

What the container may reach is set in `.ade/sandbox.yaml`:

```yaml
egress:
  presets: [anthropic, github-readonly, npm]
  allow: [api.example.com]
  on_blocked: ask
```

- Without an `egress` section the presets `anthropic`, `openai`, `github-readonly`, `npm`,
  `pypi` and `go-proxy` apply.
- `on_blocked: ask` turns blocked requests into approval requests ("Allow `example.org` for this
  workspace?") instead of failing them.
- The **Network** tab of a workspace lists allowed and blocked requests live.
- Changes to the file apply to running workspaces within seconds; resources and image apply to
  new containers.

`image` in `sandbox.yaml` selects an own image, ideally derived from
`ghcr.io/davidw475/ade-agent-base` (it contains git, Node.js, Python, Claude Code, Codex and
openvscode-server). `resources` sets memory, CPUs and process limits.

`ade gc` removes containers and networks of workspaces that no longer exist (`--dry-run` only
lists them). The daemon does this on start as well.

## 5. Approvals

Before every tool call of Claude Code, ADE checks the project's rules and, if no rule allows the
call, asks you. Requests appear on the **Approvals** page (badge in the navigation, browser
notification) and in the session view. Without a decision a request is denied after
`approvals.timeout` (default `10m`); a reason you give when denying goes back to the agent.

Rules live in `.ade/project.yaml`, separately for the sandbox and for local agents:

```yaml
approvals:
  sandbox:
    allow: ["*"]
    deny: ["Bash(git push *)"]
  local:
    allow: ["Read(**)", "Grep(**)", "Glob(**)", "Edit(**)", "Write(**)", "Bash(go test *)"]
    ask: ["Edit(.github/**)"]
```

Defaults: in the sandbox everything is allowed (the container limits the damage); locally only
reading and editing files in the workspace. Rule syntax: [configuration.md](configuration.md#adeprojectyaml).
Rule of thumb: **generous in the sandbox, strict outside.**

The same queue holds network exceptions (`on_blocked: ask`), budget increases and factory gates.
Codex and terminal sessions have no hook; Codex runs with its own `--sandbox workspace-write`
locally.

## 6. Costs and budgets

ADE records tokens and costs per session, workspace and project; the dashboard shows them in
the timeline, on the project page and on the **Agents** page.

- In the sandbox with an API key the proxy measures the usage of every API response.
- Otherwise ADE uses what the CLI reports. Codex reports only tokens; ADE converts them with its
  price table and marks the costs as estimated.
- The built-in price table can be extended or corrected with `pricing` in `config.yaml`. Models
  without a price are counted in tokens only.

**Budgets** limit costs per session (`budget.session_usd`, or when starting an agent) and per
project and month (`budget.monthly_usd`). When a limit is reached, the agent is paused and an
approval of kind *budget* asks whether to raise the limit by one step or end the session.

With user accounts, admins can also give every **user** a budget per day and per month (UTC), over
all projects: on the **Users** page or with `ade user budget --daily 20 --monthly 200 alice`
(`0` removes it). Every session a user starts counts, also the roles of their factory runs. Only an
admin can approve raising a user's budget, so nobody approves their own overspending. Everybody
sees their costs today and this month, and per project, on the **Account** page; admins see the
monthly costs per user on the **Users** page.

**Model aliases** in `config.yaml` (`models: { opus: { provider: anthropic, id: claude-opus-5-5 } }`)
let you write `opus` instead of a model ID when starting agents and in factories.

## 7. Factories and triggers

A **factory** chains role agents with gates in between, for example planner → approval →
implementer → reviewer → approval → pull request. Each role has its own model, prompt and
permissions; read-only roles (planner, reviewer) cannot change the workspace.

```sh
cd ~/git/my-repo
ade run feature --task "Add login with GitHub" --wait
```

Or **Runs → Start run** in the dashboard. ADE ships four templates: `feature`, `bugfix`,
`refactor` and `review-only` ([factory.md](factory.md#6-templates)). The **Runs** page shows the
steps, their sessions, the artifacts (plan, review, test report) and the open gates. A note you
add when approving a gate goes to the following roles; denying a gate with `on_deny` sends the
run back with your reason as feedback.
If a run fails (e.g. a usage limit in the review), **Retry** on the run page continues it in its
workspace: only the failed step runs again, or everything from an earlier step you choose
(`ade run retry <run-id> [--from <step>]`).

Own factories live in `.ade/factories/<name>.yaml` with prompts next to them; a file with the
name of a template replaces it. Format: [configuration.md](configuration.md#factory-adefactoriesnameyaml)
and [factory.md](factory.md). Before `pull_request` a human gate is required unless the step
says `unattended: true`.

**Triggers** start runs automatically, configured in `.ade/project.yaml`:

```yaml
triggers:
  - name: features
    factory: feature
    github_issues: { label: "ade:feature", authors: [your-github-name] }
  - name: nightly
    factory: deps
    inputs: { task: "Update dependencies" }
    schedule: { cron: "0 3 * * 1-5" }
```

- **GitHub issues:** ADE polls `gh issue list` and starts one run per open issue with the label;
  title and text become the task, and ADE comments on the issue at start and end.
- **Schedule:** cron expression in the system time zone; after a pause ADE catches up on the
  last missed date only.
- Triggered runs use the sandbox and need a factory budget (`budget.max_cost_usd`) by default.
  Issue texts are untrusted input: in public repositories always set `authors`.
- Triggers can be paused and resumed on the project page.

## 8. Troubleshooting

**Logs.** The daemon writes to `~/.local/share/ade/daemon.log` (also as a service;
`journalctl --user -u ade` shows start failures). For more detail run it in the foreground:
`ade serve --debug`. Each session's timeline keeps the CLI's error messages; terminal output is
stored under `~/.local/share/ade/sessions/`.

**The dashboard does not open.** Open the URL from `ade start --no-browser` manually in
Windows. If `localhost` does not reach WSL, check that localhost forwarding is enabled (default;
`localhostForwarding=true` in `%UserProfile%\.wslconfig`, or `networkingMode=mirrored`). Another
program on port 7000: set `listen: 127.0.0.1:7100` in `config.yaml`.

**"Daemon already running" / lock errors.** Only one daemon may use a data directory.
`cat ~/.local/share/ade/daemon.lock` shows its PID; `ade stop` ends it. For tests use your own configuration with a
different `listen` and `data_dir` (`ade start --config …`).

**Sandbox does not start.**

- `docker info` must work as your user (group `docker`, or rootless Docker/Podman with
  `sandbox.docker` set). The dashboard shows the detected runtime on the sandbox page.
- Image pull fails: check `docker pull ghcr.io/davidw475/ade-agent-base:latest` and disk space.
- Rootless Docker in WSL: if containers have no network, load `br_netfilter`
  (`sudo modprobe br_netfilter`), see [sandbox.md](sandbox.md#6-container-runtimes).
- `.ade/sandbox.yaml` invalid: the dashboard shows the error; new containers start only after
  it is fixed.
- Leftover containers after a crash: `ade gc`.

**The agent cannot reach a host.** Look at the workspace's **Network** tab: blocked hosts are
listed there. Add them to `egress.allow` or use a preset; `on_blocked: ask` lets you allow
them case by case.

**The agent fails right away.** Is the CLI installed and logged in (`claude --version`,
`claude` once interactively)? With an API key: is the variable set in the daemon's
environment? The service only knows `PATH` from `ade install-service` and the variables in
`~/.config/environment.d/`.

**Create PR fails.** `gh auth status` must be logged in, and `origin` must point to GitHub.
Pushes use your normal git credentials. With user accounts a user needs an own GitHub (or Azure
DevOps) token on the Account page, or a project token; with a token `origin` must be reachable
over HTTPS.

**Slow workspaces or setup.** Repositories under `/mnt/c` are slow; move them to `~/…`.
Setup commands run in every new workspace, so keep them short or use an own image with the
dependencies preinstalled.

**Disk usage.** Workspaces are full clones under `~/.ade/workspaces`; discard workspaces you no
longer need. IDE data and run artifacts are in `~/.local/share/ade/`.
