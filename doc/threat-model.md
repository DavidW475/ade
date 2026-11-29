# Threat model

Status: M11 (before 1.0). Complements [architecture.md § 7](architecture.md#7-security) and
[sandbox.md](sandbox.md). Every attack path has a countermeasure or a named residual risk. The
review of the security-critical parts (issue #95) is in [section 6](#6-review-m11).

## 1. What is protected

| Asset | Where | Why valuable |
|---|---|---|
| **Host** | The user's WSL distribution, Windows behind it | Code execution on the host = access to everything below |
| **Code** | Main repositories of the projects, branches, remotes | Manipulated commits end up in the real project on merge or push |
| **Credentials** | API keys (`providers.*.api_key`), `gh` login, SSH keys, Git credentials, subscription logins of the agent CLIs | Abuse, costs, access to further repositories and CI secrets |
| **Daemon access** | `daemon.secret`, browser session (`ade_session`), IDE sessions (`ade_ide`), proxy token, hook token | Whoever controls the daemon starts agents and merges |
| **Daemon data** | `ade.db` (tasks, outputs, egress log), logs, artifacts | Contain repository contents and prompts |
| **Budget** | Costs of the provider APIs | Endless loops or abuse cause real costs |

## 2. Attackers

| Attacker | Capability | Assumption |
|---|---|---|
| **A1 – Malicious repository or issue** | Controls files in the repository, issue texts, dependencies the setup downloads | Can steer the agent through prompt injection |
| **A2 – Prompt-injected or faulty agent** | Runs arbitrary code where the agent runs: in the sandbox (container) or, without a sandbox, on the host | Goal: escape the sandbox, get secrets, exfiltrate data, smuggle code into the main repository |
| **A3 – Foreign website in the browser** | JavaScript in the user's Windows browser, can address `localhost`, DNS rebinding | Knows no secret and no cookie |
| **A4 – Other local user** | Own account in the same WSL distribution, reaches `127.0.0.1` | No root, not in the `docker` group |
| **A5 – Network outside the machine** | Reaches ports of the machine in the LAN | – |

**Not in the model:** root on the host or members of the `docker` group (rootful Docker is
equivalent to root), a compromised Windows host, compromised provider APIs, GitHub or image
registries, attacks on the kernel or the container runtime itself (zero-days).

## 3. Trust boundaries

```
 Windows browser ──(1)── daemon 127.0.0.1:7000 ──(4)── main repo, gh, secrets
   │                        │      │
   │ ws-<id>.localhost      │(2)   │(3) Docker CLI
   └──── gateway ───────────┘      ▼
                         ┌─ agent container ──(5)── proxy container ──(6)── internet
                         │   /workspace (bind)        allowlist, secret injection
                         └─ reader container (read-only)
```

1. **Browser → daemon:** host/origin check, session cookie, tickets.
2. **IDE subdomain → gateway:** own session per workspace; the IDE's content is considered
   untrusted (it comes from the workspace).
3. **Daemon → container:** the daemon controls, the container only delivers data (events, files,
   git output). Whatever comes from the workspace is input from A2.
4. **Workspace → main repository:** only the daemon transfers, and only on an action of the user
   or a factory step (fetch to `ade/<id>`, merge, push; ADR-005, ADR-013).
5. **Agent → proxy:** the only gate to the outside; control API only with a token.
6. **Proxy → internet:** allowlist, no internal targets.
7. **Hub ↔ node (M16, planned, [multi-host.md](multi-host.md)):** the node dials the hub with an
   mTLS client certificate; the hub only sends a node the work and the credentials of the
   workspaces placed on it.

## 4. Attack paths

### 4.1 Browser (A3)

| Attack | Countermeasure | Residual risk |
|---|---|---|
| CSRF on the API | `Sec-Fetch-Site: cross-site` and a foreign `Origin` are rejected for all unsafe methods and WebSocket upgrades; cookie `SameSite=Strict`; GET routes change nothing | – |
| DNS rebinding (foreign domain → 127.0.0.1) | `Host` must be `localhost`, `127.0.0.1`, `::1` or `*.localhost` with the daemon port | – |
| Cross-site WebSocket hijacking (`/ws/…`) | Origin check also for GET with `Upgrade: websocket` | – |
| Reading API responses | No CORS; `no-store` on `/api/` and `/ws/` | – |
| Clickjacking, XSS in the dashboard | `X-Frame-Options: DENY`, CSP `default-src 'self'` without `unsafe-eval`/inline scripts, `nosniff`; React escapes output, diffs go through Monaco | `style-src 'unsafe-inline'` (for Monaco) |
| Open redirect after login | `next` only as a local path (`safeNext`) | – |
| Ticket from history or referrer | One-time, valid for 2 min, the redirect removes it from the address bar, `Referrer-Policy: no-referrer` | – |
| Login CSRF | Tickets are only issued with the daemon secret | – |
| A team member reads or controls projects they don't belong to (M15) | Every route has a permission and a project scope (`routePerms`, ADR-036), checked before the handler, fail closed; lists and WebSocket streams only for visible projects; foreign projects answer 404; IDE tickets and PTY input need `work`, deliveries and gates `maintain`; decisions record the deciding user | With `remote.users_without_sandbox`, sandbox-less workspaces run with the daemon's user permissions for every user with `work` (off by default: users only work in the sandbox, #182) |
| A team member's agent uses somebody else's provider key, or stored keys leak (ADR-038) | Credentials per user and project, AES-256-GCM at rest with a 0600 key file outside the database, bound to owner and name; the API never returns a value (last four characters only) and logs only names; the proxy policy follows the user of the workspace's running agent; users get the host's keys only with `remote.share_host_credentials` | Whoever can read `data_dir` (the daemon user) can decrypt them; a terminal of another user in the same workspace uses the running agent's key |
| A team member's push or pull request goes out under somebody else's SCM account (#142, ADR-042) | Push, pull request and merge use the acting user's token (the run's creator for factory steps), else the project's; without one a user's delivery fails instead of using the host's login (unless `remote.share_host_credentials`); the token goes to git through the environment and an inline credential helper (the user's own helpers are switched off, nothing is written to disk or the command line), to `gh` as `GH_TOKEN`, and only over HTTPS | A project token is shared by everybody in the project without their own; reading PR states falls back to the host's login |
| A team member denies having done something, or an intrusion goes unnoticed (#144, ADR-043) | Append-only audit log of logins (also failed ones), user, member, token and credential changes, deliveries, approvals (incl. the policy's), egress exceptions, agent and run starts, with actor, IP and project; only successful requests; never secret values; admins see everything, maintainers their projects | Whoever controls the daemon user can edit the database; read access to the dashboard alone can't |
| A team member escapes to the host through a workspace without sandbox (#182, ADR-045) | Users who aren't admins can't create host workspaces, start agents, runs, terminals or the IDE in one, send input to its sessions or allow its tool calls (API 403 at every entry point); new workspaces of users are put into the sandbox | `remote.users_without_sandbox` lifts it; admins and the owner are trusted with the host |
| A team member approves their own run's changes (#169) | With `approvals.require_other_user` the starter of a run can't approve its gates (API 403, read from the current `project.yaml`); an admin override needs an explicit confirmation and is logged | Without the option one maintainer can start and approve; an admin can override; auto-merge policies approve without a person |
| A team member runs up costs (#142, ADR-041) | Budgets per session, per project and month, and per user and day/month over all projects; the user's budgets are re-read on every check, so lowering one stops running sessions at the next turn; a user budget approval can only be decided by an admin; costs are stored with the user's name, so they stay attributed after sessions are deleted | Costs are measured after a turn: a session can exceed a budget by the cost of one turn; usage not attributable to a session (proxy usage of a workspace whose CLI reports itself) counts for no user |
| Stolen or leaked API token (ADR-037) | Tokens are 256-bit, stored hashed, expire (CLI 90 days, at most 1 year), can be revoked and are read-only if wanted; tokens can't create tokens or approve CLI logins; the CLI keeps them in a 0600 file and refuses a readable one; `ade login` codes are confirmed in a signed-in browser, single use, 10 minutes | A write token has the user's full permissions until revoked |
| Login through a foreign or forged identity (OIDC, #165, ADR-044) | Authorization code flow with PKCE (S256), single-use state bound to the browser by an `HttpOnly`, `Secure` cookie, nonce; the ID token is verified against the issuer's JWKS (signature, issuer, audience, expiry); identities are matched by issuer and subject, a prepared account only by a verified e-mail address and only once; `allowed_domains` needs a verified address, `allowed_groups` a group claim; admins are never created automatically; failed logins count towards the login limit and the audit log | Whoever controls the provider (or an account there that passes the restrictions) gets in; with `auto_create` every such account becomes a user |
| Account takeover on the remote listener (ADR-035) | Passkeys only (no passwords): phishing-resistant, bound to the public host; user verification required; sign counters checked; invitations single-use, 7 days, stored hashed; sessions 256-bit, stored hashed, 30 days, revocable, end when the user is disabled; once a user exists, ticket links no longer work remotely; failed passkey logins count towards the login limit | A stolen unlocked device with the passkey; an admin can create accounts |
| Remote listener (`remote`, ADR-034): attacker in the network | Off by default; TLS only (HTTP/1.1, TLS ≥ 1.2), `Host` must be the public host or `ws-<id>.<host>` with its port, `Origin` must be `https://` on that host; the daemon secret is never accepted there; cookies `Secure`, HSTS; at most 10 failed logins per IP and minute | Until user accounts (M15) every valid login link gives full access; a self-signed CA must be distributed and protected |

### 4.2 IDE and gateway (A2 via the IDE, A3)

| Attack | Countermeasure | Residual risk |
|---|---|---|
| IDE content (extensions, webviews, servers in the container) calls the dashboard API | Own origin `ws-<id>.localhost`; the dashboard cookie is host-only for `localhost` and is not sent; the origin check rejects subdomains for the dashboard | – |
| One IDE accesses another | Cookie `ade_ide` host-only per subdomain and bound to exactly one workspace; the origin must be the own subdomain | – |
| Stealing the IDE's connection token | The gateway inserts the token itself and removes `vscode-tkn` and `ade_ide` from the request; the browser never sees it | Code in the container can read the token (it belongs to the agent there anyway) |
| Cookie tossing (`Set-Cookie; Domain=localhost` from the IDE) | Browsers reject `Domain=localhost` as a public suffix; a planted cookie would only be an invalid session | Logout (denial of service) |
| IDE session survives logout | IDE sessions depend on the dashboard session and end with it | – |

### 4.3 Sandbox: escape and host access (A2)

| Attack | Countermeasure | Residual risk |
|---|---|---|
| Escalating privileges in the container | `--cap-drop ALL`, `no-new-privileges`, no privileged mode, no Docker socket, non-root (rootful/Podman) or root without capabilities in the user namespace (rootless Docker, ADR-023) | Kernel or runtime vulnerabilities |
| Reading or writing host files | Only the workspace is mounted (`/workspace`), never the main repository; `checkMountPath` rejects unsuitable paths | – |
| Exhausting resources (fork bomb, memory) | `--memory`, `--cpus`, `--pids-limit` (default 4g/2/512; without delegated cgroup controllers the sandbox does not start) | Disk space in the workspace is unlimited |
| The workspace's git configuration (`core.fsmonitor`, filters, hooks) runs code in the daemon | git commands in sandbox workspaces run in the container (`git.Worktree` with runner, #41); always `core.hooksPath=/dev/null`, `core.fsmonitor=false` | – |
| Fetch from the workspace into the main repository | Runs on the host, starts `upload-pack` in the workspace; git only honors `uploadpack.packObjectsHook` from protected configuration, not from the repository's; `--no-recurse-submodules`, `--no-tags` | With `objects/info/alternates` or a `.git` file the agent can pull objects of other repositories on the host into `ade/<id>`; they show up in the diff before the merge |
| Symlinks in the workspace point to host files | Diff and file view read through git (symlink = link target as text) | – |
| Read-only roles write after all | The reader container mounts the workspace `readonly` | – |
| Files with a foreign owner in the workspace | UID mapping per runtime (ADR-023), tested under all three runtimes | – |
| Manipulating the proxy binary | Mounted read-only, proxy container `--read-only`, not part of the workspace | – |

### 4.4 Network and secrets (A2)

| Attack | Countermeasure | Residual risk |
|---|---|---|
| Direct internet access | The agent is only attached to the internal network (`--internal`), no DNS (`--dns` to a dead end); the only way is the proxy | – |
| Internal targets (host, other containers, LAN, cloud metadata) through the proxy | Block list of all private, loopback, link-local, multicast and tunnel networks (IPv4, IPv6, IPv4-mapped, IPv4-compatible, 6to4, Teredo, NAT64); the IP actually connected to is checked in the dialer's `Control`, i.e. after name resolution (DNS rebinding) | Public IPs of the host itself (rare under WSL) |
| Exfiltration through allowed hosts | Allowlist as narrow as possible; egress log with bytes per target in the dashboard; `on_blocked: ask` | Data can flow out through any allowed target (e.g. a gist via `api.github.com`); without TLS interception the proxy only sees host and port |
| Reading API keys | Keys only live in the proxy; the agent sends a placeholder to `/p/<provider>/`, the proxy replaces `Authorization`/`X-Api-Key` and only sends the key to the provider's fixed upstream; plain HTTP and CONNECT never get a key | The agent can *use* the key through the proxy (limited by budgets) |
| The proxy's control API (policy, secrets, answers to questions) | Bearer token (constant-time comparison), only the daemon knows it; locked without a token; port only published on `127.0.0.1` | – |
| Proxies of other workspaces | Docker: `enable_icc=false` in the egress network; agents only reach their own internal network | Podman: proxies reach each other (the control API is still protected by its token, doc/sandbox.md § 6) |
| Forging approvals (hook, egress questions) | Hook token per session; answers only through the authenticated daemon API | Many questions are annoying (denial of service) |
| Subscription logins of the CLIs | Without a sandbox they are on the host; in the sandbox the Claude subscription token (`oauth_token`) stays in the proxy like an API key; a `/login` inside the container stays in that container | – |

### 4.5 Smuggling code into the project (A1, A2)

| Attack | Countermeasure | Residual risk |
|---|---|---|
| Manipulating the main repository (hooks, branches, configuration) | The workspace is a separate clone without a remote to the main repository (ADR-005); only the daemon transfers | – |
| Malicious code in the result | Merge and PR only after review in the dashboard (diff against the base); factories with `gate: human` before `pull_request` | A review overlooks something |
| `.ade/*.yaml` in the result widens sandbox, approvals or factories | The configuration is read from the main repository, never from the workspace; it only applies after the merge | Inattentive review of `.ade/` |
| Workflows in the PR branch (`.github/workflows/`) run with the repository's secrets | PRs are created by a push into the same repository; `pull_request` needs a gate before it, after which no writing role runs (#103). Without a gate (`unattended: true`) the run waits for an approval as soon as the diff changes `.github/workflows/`, `.github/actions/` or `.ade/`; gate and review highlight these paths | Unattended runs push other changes unreviewed, such as build scripts that an existing workflow calls |
| Prompt injection through issue texts (triggers) | Only issues with a label (only users with triage permission set them); run in the sandbox; gate before the PR | The issue text itself comes from arbitrary users |
| Malicious project configuration (`setup`, factories) | Registering a project means trusting its `.ade/` configuration; without a sandbox, setup and agent run on the host | Without a sandbox A2 = code execution on the host (a deliberate choice, notice in the dashboard) |
| Auto-merge merges malicious or broken code without a human (M14) | Off unless the project sets `auto_merge` in `project.yaml` (read from the main repository, never from the workspace); only up to risk `medium` from deterministic rules (ADR-030) – workflows, CI files, `.ade/`, possible secrets and the project's critical paths are always `critical`; requires passed `gate: checks` for exactly these changes (ADR-031) and green PR checks at the provider; merge through the provider, so branch protection and required reviews apply; never after a human denied the gate; daemon-wide `auto_merge: false` and a pause; every decision is stored with `decided_by: policy` and reasons (ADR-033) | Code that passes the checks and stays below the risk threshold can still be wrong or malicious (e.g. a subtle backdoor in a small change); the risk rules depend on the project maintaining its critical paths |
| Checkout filters during the merge | The merge in the main repository uses the filters from the *user's* configuration (e.g. LFS); `.gitattributes` from the result can only select among them | – |

### 4.6 Local access (A4, A5)

| Attack | Countermeasure | Residual risk |
|---|---|---|
| Reaching the daemon from the LAN | Listens only on `127.0.0.1`; published container ports only on `127.0.0.1` | WSL mirrored mode (`networkingMode=mirrored`) does not change this as long as it binds to 127.0.0.1 |
| Reading the daemon secret, database, logs | Data directory `0700` (enforced at start), `daemon.secret`, database (incl. `-wal`/`-shm`), logs, tokens `0600`; workspaces directory `0700` | – |
| Calling the API without the secret | Every route except `/api/health` needs a session or the secret; the hook only with the hook token | – |
| Grabbing the session cookie through another port | In browsers cookies apply to all ports of a host; `HttpOnly` | A local service at `localhost:<other port>` that the user opens in the browser receives `ade_session`. Whoever runs such services usually has access to the account anyway |
| IDE and control ports on 127.0.0.1 | Connection token (IDE) or bearer token (proxy) | – |

### 4.7 Supply chain

| Attack | Countermeasure | Residual risk |
|---|---|---|
| Manipulated openvscode-server | Download with a fixed SHA-256 checksum | – |
| Manipulated release or image | Checksums, SBOM and build provenance (attestation) for binary and images (#97); `install.sh` verifies the checksum | Verifying the attestation is up to the user (`gh attestation verify`) |
| Manipulated self-update (#125, ADR-040) | Only HTTPS downloads of the release's own assets; SHA-256 from `checksums.txt` of the same release, `gh attestation verify` when gh is logged in; the new binary must run and report the expected version before it replaces the old one atomically; only the owner and admins may start it (`POST /api/update`, host/origin check); development builds never update; `update.check: false` makes no requests | Without gh, a compromised GitHub release (archive and checksums together) is not detected; the update check tells GitHub the daemon's IP address |
| Known vulnerabilities in dependencies and Go | Toolchain pinned in `go.mod` (`toolchain`); `govulncheck` and `npm audit` on every PR and weekly; few dependencies, no cgo | Published binaries stay vulnerable until the next release |

### 4.8 Hub and nodes (M16, design: [multi-host.md](multi-host.md#9-security), ADR-047)

Enrollment, connection, drain and revoke exist since #147 (`internal/cluster`); the rest are
requirements for #148–#151.

| Attack | Countermeasure | Residual risk |
|---|---|---|
| Compromised node | Credentials only for the sessions placed on it, in memory, for their duration; no access to other nodes (nodes never connect to each other); every node action recorded in the audit log; certificate revocation; labels keep sensitive projects on dedicated nodes | It reads the code and the credentials of the sessions running on it |
| Fake node joins | Single-use, 15-minute enrollment tokens from an admin, stored hashed; at most 10 failed enrollments per IP and minute; client certificates from a node CA separate from the TLS CA, identity only from the hub-issued subject; only the latest serial of a node is accepted; revocation checked on every connect | A leaked token within its 15 minutes |
| Fake hub (node talks to an attacker) | The token carries the pin of the hub's key: the node checks it before sending the token and on every connection (or accepts a publicly valid certificate for the hub's name) | Whoever gets a token and controls the network can't impersonate the hub without its key |
| Network attacker between hub and node | TLS ≥ 1.2 with mTLS; the node listens on no port | – |
| Node exhausts the hub (events, streams) | Flow control per stream, limits on message size and buffered events | – |

## 5. Residual risks at a glance

1. **Without a sandbox** the agent has the user's permissions. The sandbox is the actual boundary.
2. **Exfiltration through allowed targets** cannot be prevented without TLS interception (backlog).
3. **Human review** is the last line against malicious code in the result, also in `.ade/` and
   `.github/workflows/`. With an `auto_merge` policy the project gives up that line for low-risk
   changes and relies on its checks, CI and branch protection instead.
4. **Kernel and runtime vulnerabilities** are beyond what ADE can do; rootless Docker or Podman
   reduce the damage (ADR-023).
5. **Cookies are not bound to ports.** Local web services of another origin see the session
   cookie.
6. **Podman** does not isolate the proxy containers from each other.

## 6. Review M11

Checked as part of #95. Findings are fixed (with a test) or filed as an issue.

**Gateway and auth** (`internal/api`, `internal/gateway`)
- [x] Host check before all routes, origin check for unsafe methods and WebSocket upgrades
- [x] All routes except `/api/health` with `requireAuth`/`requireSecret`; hook with its own token
- [x] Cookies `HttpOnly`, `SameSite=Strict` (dashboard) or `Lax` (IDE, cross-site navigation), host-only, path `/`
- [x] Tickets one-time, 2 min, 256 bits; IDE tickets bound to workspace and dashboard session
- [x] The IDE's connection token only in the gateway; secrets compared in constant time
- [x] `ReadHeaderTimeout` against hanging connections

**Proxy** (`internal/proxy`)
- [x] Block list incl. IPv6, IPv4-mapped, 6to4, Teredo, NAT64; check in the dialer's `Control`
- [x] **Fixed:** IPv4-compatible addresses (`::/96`, e.g. `::127.0.0.1`) and site-local (`fec0::/10`) were missing
- [x] CONNECT targets checked against allowlist and block list; secret injection only to the fixed upstream, incoming credential headers are replaced
- [x] Control API only with a token, port only on 127.0.0.1

**Container hardening** (`internal/sandbox`)
- [x] Mounts: only the workspace (agent), workspace read-only (reader container), binary read-only (proxy)
- [x] `cap-drop ALL`, `no-new-privileges`, `--init`, limits, no Docker socket, proxy `--read-only`
- [x] **Fixed:** `ade.db` (with `-wal`/`-shm`) was created with the umask's permissions (usually `0644`), now `0600`; an existing data directory readable by others is set to `0700` at start

**Dependencies**
- [x] **Fixed:** `monaco-editor` 0.57 brought DOMPurify ≤ 3.4.16 (5 advisories, low); now 0.58
- [x] **Fixed:** CI and release built with Go 1.26.0 (`go-version-file` without `toolchain`), the standard library had 34 reachable vulnerabilities (among others `crypto/x509`, `net/http`); now `toolchain go1.26.11` in `go.mod`
- [x] `govulncheck` and `npm audit` as workflow `audit.yml` on PRs, on `main` and weekly

**Filed as an issue**
- [x] **Fixed (#103):** a factory without a gate before `pull_request` pushed unreviewed agent code (incl. workflows)

## 7. Review M15: remote and multi-user operation

Checked as part of #145. Attackers considered in addition to A1–A5: an **attacker in the
network** of the remote listener, a **malicious or compromised team member** (valid account,
some project role), a **stolen session cookie or API token**, and an **agent that tries to reach
another user's resources**.

**TLS, host and origin** (`internal/daemon`, `internal/api/guard.go`)
- [x] Remote listener TLS only (≥ 1.2), HSTS, `Host` must be the public host or `ws-<id>.<host>`, `Origin` must be that host over https; the daemon secret is never accepted there
- [x] Security headers on every answer (CSP without inline scripts, `frame-ancestors 'none'`, `no-referrer`, `nosniff`)

**Sessions, passkeys, OIDC, tokens** (`internal/account`, `internal/api`)
- [x] Session cookies `HttpOnly`, `Secure`, `SameSite=Strict`, stored hashed, revocable; a disabled user loses sessions and tokens at once; roles are read on every request
- [x] Passkeys with user verification and discoverable credentials; invitations single-use
- [x] OIDC with PKCE, state bound to the browser, nonce, JWKS verification; e-mail linking only with a verified address
- [x] **Fixed:** the reason of a failed OIDC login came back in the URL (`?login_error=`), so a link from elsewhere could put its own text on ADE's login page; now a short-lived cookie

**Permissions on every route** (`internal/api/permissions.go`)
- [x] Every REST and WebSocket route has a permission and project scope (test fails closed)
- [x] **Fixed:** a developer could create a *lasting* network exception (`allow_workspace`, `allow_project`) by deciding an egress approval, although adding one directly needs maintainer; now both need maintainer, allowing once stays with developers
- [x] **Fixed:** a user's IDE session wasn't bound to their login (only the owner's ticket sessions were): it stayed valid for 7 days after logout, disabling the account or removal from the project. Now IDE tickets and sessions of users are re-checked every 15 s against the session or token and the project role
- [x] **Fixed:** open WebSockets (event stream, terminal) of a user stayed connected after logout, disabling or losing the role; they are now re-checked every 15 s and closed
- [x] User budgets can only be raised by admins; the four-eyes rule (`approvals.require_other_user`) for gates

**Per-user secrets** (`internal/credential`, `internal/daemon/credentials.go`)
- [x] AES-256-GCM at rest, key file `0600`, bound to owner and name, write-only API; SCM tokens only to git through the environment and to `gh` as `GH_TOKEN`; users don't fall back to the host's credentials unless `remote.share_host_credentials`

**Audit** (`internal/api/audit.go`)
- [x] Logins (also failed ones), user/member/token/credential changes, deliveries, approvals (incl. policy), egress exceptions, agent/run start and stop
- [x] **Fixed:** opening the IDE, creating workspaces and stopping agents were not recorded

**Filed as an issue**
- [x] **Fixed (#182):** without a sandbox, agents, terminals, the IDE and workspace setup of *any* developer ran as the daemon user, who can read `credentials.key` and the database – every user's credentials and admin rights. Users who aren't admins now only execute in sandbox workspaces (opt-out `remote.users_without_sandbox`)

