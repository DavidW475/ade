# Milestones

Every milestone delivers something **usable** and builds on the previous one.
Per milestone: goal, scope, acceptance criteria and points deliberately **not** included.

```mermaid
flowchart LR
    M0[M0 Foundation] --> M1[M1 Projects & workspaces]
    M1 --> M2[M2 Agent sessions]
    M2 --> M3[M3 Browser IDE]
    M2 --> M4[M4 Review & delivery]
    M3 --> R1{{v0.1 usable locally}}
    M4 --> R1
    R1 --> M5[M5 Docker sandbox]
    M5 --> M6[M6 Egress proxy & secrets]
    M6 --> R2{{v0.2 secure}}
    R2 --> M7[M7 Approvals]
    R2 --> M8[M8 Multi-provider & costs]
    M7 --> M9[M9 Factory v1]
    M8 --> M9
    M9 --> R3{{v0.3 factories}}
    R3 --> M10[M10 Factory v2 & triggers]
    M10 --> M11[M11 Release 1.0]
    M11 --> M12[M12 Integrations]
    M12 --> M13[M13 SCM providers]
    M13 --> M14[M14 Auto-merge by risk]
    M13 --> M15[M15 Remote access & multi-user]
    M15 --> M16[M16 Multi-host]
```

---

## M0 – Foundation

**Goal:** an empty but clean project that builds, tests and starts.

- Go module `github.com/DavidW475/ade`, structure as in [architecture.md](architecture.md#10-repository-layout)
- `ade serve`: HTTP server on `127.0.0.1:7000`, `GET /api/health`
- Load the configuration (`~/.config/ade/config.yaml`, defaults if missing)
- SQLite store with a migration mechanism (first table: `projects`)
- Frontend scaffold (Vite + React + TS), served via `go:embed`, shows "ADE is running"
- Auth: one-time token at start → cookie; `Host`/`Origin` check
- `ade start`: start the daemon (if needed) and open the browser on Windows (`wslview`/`explorer.exe`)
- GitHub Actions: lint, test, build; `LICENSE` (Apache-2.0), `README.md`, `CONTRIBUTING.md`

**Done when:**
- [x] `make build` produces a single binary with an embedded frontend
- [x] `ade start` opens the dashboard in the Windows browser
- [x] Requests with a foreign `Host` header are rejected
- [x] CI is green

**Not included:** agents, Docker.

---

## M1 – Projects & workspaces

**Goal:** register repositories and create isolated working copies.

- `ade project add <path>` and in the dashboard; warning for paths under `/mnt/*`
- Read `.ade/project.yaml` (base branch, setup commands)
- Create a workspace: `git clone --local` to `~/.ade/workspaces/<id>`, branch `ade/<id>`,
  store `base_commit`
- Workspace list per project, status, deletion
- Diff endpoint `GET /api/workspaces/{id}/diff` (file list + patches)

**Done when:**
- [x] A repository can be registered and appears in the dashboard
- [x] Workspaces can be created and deleted without changing the main repository
- [x] Manual changes in the workspace appear in the diff endpoint

**Not included:** agents, merge.

---

## M2 – Agent sessions (local)

**Goal:** start an agent in the workspace and watch it live.

- Adapter interface; adapters `pty` (any command) and `claude` (`stream-json`)
- Process with PTY in the workspace directory, controlled environment
- Normalize events, store them in SQLite, stream them via WebSocket (with replay from `seq`)
- Dashboard: start an agent (project, task, adapter), timeline, live terminal (xterm.js), send a
  follow-up instruction, stop
- Daemon restart: mark running sessions as "interrupted", resume if the CLI supports it

**Done when:**
- [x] Claude Code solves a small task in the workspace; tool calls appear live in the timeline
- [x] Closing and reopening the browser shows the complete history
- [x] An interactive terminal (`pty` adapter with `bash`) works in the browser

**Not included:** sandbox, IDE, approvals.

---

## M3 – Browser IDE

**Goal:** "jump" from the dashboard into an agent's workspace.

- openvscode-server as a local process per workspace (start on demand, stop when idle)
- Gateway: `ws-<id>.localhost:7000` → IDE port, incl. WebSocket, token forwarding
- "Open IDE" button in the agent and workspace views
- Open VSX configured as the extension source

**Done when:**
- [x] A click on "Open IDE" shows the workspace with file tree, editor and terminal
- [x] The agent's changes appear live in the IDE
- [x] The IDE is not reachable without a valid ADE session

**Not included:** IDE in the container (comes with M5).

---

## M4 – Review & delivery

**Goal:** review and take over an agent's result. → **Release v0.1**

- Diff view in the dashboard (Monaco Diff Editor), file list
- Actions: **Merge** (locally into the base branch), **Create PR** (push + `gh pr create` from the
  host), **Feedback** (new session in the same workspace with a comment), **Discard**
- Automatic WIP commit at the end of a session; branch via `fetch` into the main repository

**Done when:**
- [x] Complete flow: task → agent → look at the diff → PR on GitHub
- [x] The feedback loop produces a second commit on the same branch
- [x] Discard removes workspace and branch without leftovers

**v0.1:** README with installation instructions, first GitHub release (binary for linux/amd64).

---

## M5 – Docker sandbox

**Goal:** agent and IDE run isolated in a container. Details: [sandbox.md](sandbox.md).

- Image `ade-agent-base` (Dockerfile in `images/agent-base`, CI builds and pushes to GHCR)
- Per workspace: container with mount `/workspace`, non-root, `cap-drop ALL`, limits
- Agent sessions via `docker exec` with PTY; openvscode-server in the container, the gateway
  points to it
- `.ade/sandbox.yaml`: image, resources; "Sandbox" switch when starting an agent
- Labels + `ade gc`; reconciliation after a daemon restart

**Done when:**
- [x] Agent start with sandbox: agent and IDE run in the container, the result ends up in the workspace
- [x] The container sees neither the main repository nor the user's `$HOME`
- [x] `ade gc` removes orphaned containers

**Not included:** network restriction (in M5 the container still has a normal network – mark it
in the UI).

---

## M6 – Egress proxy & secrets

**Goal:** the sandbox may only reach approved targets; no secrets in the container.
→ **Release v0.2**

- Internal network per workspace + proxy container (`ade proxy`)
- Allowlist (presets + own entries), hot reload of the policy
- Egress events → dashboard view "Network" (allowed/blocked)
- Secret injection through base URLs (`/p/<provider>/…`), first for Anthropic
- Check and secure the DNS behavior

**Done when:**
- [x] `curl https://example.com` in the container fails, `curl https://registry.npmjs.org` (preset `npm`) works
- [x] Claude Code works in the sandbox without the API key being readable in the container (`env`, files)
- [x] A program that ignores `HTTP_PROXY` does not reach the internet

---

## M7 – Approvals & policies

**Goal:** the human decides about critical actions – centrally and asynchronously.

- Approval service + queue in the dashboard (with badge/browser notification)
- `ade hook pretooluse` for Claude Code; call through the proxy to the daemon, blocking with a
  timeout
- Approval for a blocked domain ("once / always / deny") → the policy is updated
- Rules per project: which tools/commands are allowed without asking (separately for
  sandbox/local)

**Done when:**
- [x] An agent waits for an approval, the user confirms in the browser, the agent continues
- [x] A blocked domain can be allowed permanently with one click

---

## M8 – Multi-provider & costs

**Goal:** several agent CLIs and models; full cost control.

- Adapter `codex` (and possibly others); model aliases in the configuration
- The proxy counts tokens per workspace/session (from API responses), costs in the dashboard
- Budgets per session/project with pause + approval when exceeded
- Optional: LiteLLM as a provider

**Done when:**
- [x] Two different agent CLIs run in parallel in separate sandboxes
- [x] Costs per session are shown and a budget stops an agent

---

## M9 – Software factory v1

**Goal:** several role agents as a pipeline. Details: [factory.md](factory.md). → **Release v0.3**

- Load and validate factory YAML; linear steps, `gate: human`, artifacts
- Run state machine in SQLite, resuming after a restart
- Read-only roles with a read-only mount
- Dashboard: runs, pipeline view, current role, view artifacts
- `ade run <factory> --task "…"`
- Template `feature`

**Done when:**
- [x] `feature` factory: planner → (gate) → implementer → reviewer → (gate) → PR runs through
- [x] Planner/reviewer cannot change files in the workspace

---

## M10 – Factory v2 & triggers

- Parallel steps, conditions (`when`), loops with `max_iterations`
- Structured artifacts with schema validation
- Triggers: GitHub issues with a label, schedule
- Templates `bugfix`, `review-only`, `refactor`

**Done when:**
- [x] Reviewer rejects → implementer gets comments → second pass → approval
- [x] A labeled GitHub issue automatically starts a run and ends as a PR

---

## M11 – Release 1.0

- Install script, `ade install-service` (systemd user service in WSL)
- Rootless Docker / Podman tested
- Security review (gateway, proxy, container hardening), threat model document
- Docs: user guide, configuration reference, writing adapters (contributor guide)
- Releases via GoReleaser, images versioned in GHCR
- Repository language English (docs, code, UI)

---

## M12 – Integrations

**Goal:** ADE works on hosted repositories and around the factory without manual steps.

- MCP servers for agents, provider integrations
- Projects from a GitHub repository instead of a local clone (#124)
- Self-update from the dashboard (#125, done)

**Done when:**
- [ ] A project added as `github:owner/name` without a local checkout runs a factory up to a PR

---

## M13 – SCM providers

**Goal:** pull requests, issues and merges through a provider interface; Azure DevOps next to
GitHub.

- `internal/scm` with GitHub (`gh`) and Azure DevOps (REST) providers (#132, #133)
- Issue triggers through the provider, incl. Azure DevOps work items (#134)
- Remote projects for every provider and plain git URLs (#135)

**Done when:**
- [ ] An Azure DevOps repository gets PRs from "Create PR" and from a factory run
- [ ] A tagged Azure DevOps work item starts a run that ends in a linked PR
- [ ] No `gh` call outside `internal/scm/github`

**Not included:** GitLab and Bitbucket (possible as further providers).

---

## M14 – Auto-merge by risk

**Goal:** low-risk results are merged without a human; the human approves the policy.

- Deterministic risk assessment of a diff, `risk.json`, `risk.*` in conditions (#136)
- `auto_merge` policy in `project.yaml`, approval by policy, merge through the provider (#137);
  needs PR state tracking (#128) and `gate: checks` (#130)
- Traceability in the dashboard, global pause (#138)

**Done when:**
- [x] A low-risk run with green checks and an approving review is merged without interaction and
  the history shows "approved by policy" with reasons
- [x] Changes to `.ade/`, CI files or critical paths are never merged automatically

---

## M15 – Remote access & multi-user

**Goal:** ADE runs on a server and is used by a team.

- Remote mode with TLS and host check for a public URL (#139)
- User accounts with passkeys and OIDC (#140), roles and project membership (#141)
- Per-user credentials and budgets (#142), API tokens and `ade login` (#143)
- Audit log (#144), security review and threat model (#145)
- Users work only in sandbox workspaces (#182, from the review)

**Done when:**
- [x] Two users work on the same ADE over HTTPS, each only sees their projects, uses their own
  credentials, and every decision records who made it
- [x] The CLI works from another machine after `ade login`

**Not included:** passwords (passkeys and OIDC only).

---

## M16 – Multi-host

**Goal:** one hub, several nodes (PCs/servers) that run workspaces, sandboxes and agents.
Design: [multi-host.md](multi-host.md), ADR-047.

- Design and ADR hub/node (#146); enrollment and mTLS connection (#147)
- Workspaces, sessions and sandboxes on nodes (#148), IDE through the hub (#149)
- Mirrors and delivery on nodes (#150), scheduling with placement and queue (#151)
- Nodes page in the dashboard (#152)

**Done when:**
- [ ] A factory run started on the hub runs completely on a node (terminal, IDE, approvals) and
  ends in a PR
- [ ] Runs are spread over several nodes and wait when none fits

---

## Later ideas (backlog)

- TLS interception in the proxy for rules on path/method level
- Disposable WSL distros as an alternative sandbox (`wsl --import`)
- Shared memory / project knowledge across sessions
- MCP hub: manage MCP servers centrally and allow them per role
- Mobile view for approvals on the go
