# Multi-host: hub and nodes

Design for M16 (#146, ADR-047). Today one daemon does everything on one machine. With
multi-host, **one hub** keeps the state and the dashboard, and **nodes** (other PCs, servers,
later Kubernetes, #171) run the work: workspaces, sandboxes, agents and IDEs. All roles are the
same binary.

## 1. Goals and non-goals

**Goals**

- Move the heavy work (containers, agent CLIs, IDEs, clones) off the machine that runs the
  dashboard, and add machines when more agents should run in parallel.
- Nodes behind NAT or a firewall work: the node dials the hub, never the other way round.
- One place for users, permissions, credentials, approvals, costs and the audit log (M15).
- `ade serve` without a role keeps working exactly as today (`--role all`).

**Non-goals (for M16)**

- High availability of the hub (one hub; its SQLite stays the store of record).
- Moving a running session between nodes. A session lives and dies on its node.
- Nodes that trust each other: nodes never talk to each other, only to the hub.
- Windows/macOS nodes (the design doesn't prevent them; WSL/Linux first).

## 2. Roles

```
            browser                         browser (IDE ws-<id>.<host>)
               │ HTTPS                           │
         ┌─────▼──────────────────────────────────▼─────┐
         │                     hub                      │
         │ API · dashboard · accounts · projects        │
         │ factory runner · triggers · approvals        │
         │ scheduler · store of record (SQLite) · audit │
         │ credentials (encrypted) · IDE gateway        │
         └──────▲──────────────────────────▲────────────┘
                │ WSS + mTLS (dialed by     │
                │ the node, multiplexed)    │
         ┌──────┴───────────┐       ┌───────┴──────────┐
         │      node A      │       │      node B      │
         │ workspaces       │       │ workspaces       │
         │ sandboxes, proxy │       │ sandboxes, proxy │
         │ agent processes  │       │ agent processes  │
         │ IDE servers      │       │ IDE servers      │
         │ repo mirrors     │       │ repo mirrors     │
         │ local state      │       │ local state      │
         └──────────────────┘       └──────────────────┘
```

| Role | `ade serve --role …` | Runs |
|---|---|---|
| all | `all` (default) | everything in one process, as today; the "local node" is in-process |
| hub | `hub` | API, dashboard, accounts, projects, factory runner, triggers, approvals, scheduler, store, audit, IDE gateway |
| node | `node` | workspaces, sandboxes and egress proxies, agent processes, IDE servers, repository mirrors, a local store for its own state |

A hub can also have its **local node** (the in-process implementation), so a single machine is
just the special case "hub + one local node". This is how `--role all` is implemented, so the
hub code always goes through the same interfaces.

## 3. What becomes remote

The hub calls the node-side modules through interfaces; there is a **local** implementation
(today's managers, in-process) and a **remote** one (RPCs over the node connection). Inventory of
the in-process calls today (callers: `api`, `factory`, `trigger`, `daemon`, `agent`):

| Module (node side) | Operations the hub calls | Streams |
|---|---|---|
| `workspace.Manager` | `Create`, `Get`/`GetView`/`List`, `Delete`/`DeleteAll`, `WaitSetup`, `Diff`, `File`, `State`, `Risk`, `RunCheck`, `Collect`, `Merge`, `PullRequestDraft`, `PullRequest`, `RefreshPR`, `MergePR`, `StartBaseMerge`/`PendingBaseMerge`/`FinishBaseMerge`/`AbortBaseMerge`, `SandboxDefault` | setup output |
| `agent.Manager` | `Start`, `StartRole`, `Get`/`List`, `Input`, `Stop`, `Dismiss`, `Feedback`, `ResolveConflicts`, `Events`, `LastMessage`, `TurnError`, status listener | event stream (`Subscribe`), terminal (`AttachTerminal`) |
| `sandbox.Manager` | `Available`, `Runtime`, `Image`, `Get`, `GC`, `SecretProviders`; per workspace: policy push to the egress proxy | egress events, proxy usage (tokens) |
| `ide.Manager` | `Start`, `Stop`, `Status`; `Acquire` (gateway) | IDE HTTP/WebSocket bytes |

Not remote: `project`, `factory`, `trigger`, `approval`, `account`, `credential`, `audit`,
`scm` reads for triggers, `risk` rules (the node computes the diff, the hub can also compute risk
from it), `store` of record.

Store split: rows that the hub needs for lists, permissions and history stay in the hub's
SQLite (`workspaces`, `sessions`, `events`, `usage`, …) with a new column **`node_id`**. The node
keeps a small local store for what must survive a node restart while it is offline (running
sessions, unsent events, the workspaces it holds).

## 4. Connection

- The node dials `wss://<hub>:<hub.listen>/node/connect` with a **client certificate** (mTLS).
  The hub has its own listener for nodes (`hub.listen`, ADR-048) with the remote listener's TLS
  certificate: it asks for client certificates of the node CA, which a browser-facing listener
  shouldn't do. One long-lived connection per node.
- **RPC** (ADR-049): small JSON messages on the control connection – `call {id, method, params,
  timeout}` from the hub, `result {id, value | error + apperr kind}` from the node; calls run in
  parallel on the node, the hub's deadline travels with the call, a call ends with "node offline"
  when the connection drops. Method names `workspace.Create`, `agent.Input`, …
- **Byte streams** (events, PTY, IDE, setup output): the hub sends `stream {id, kind, params}`,
  the node dials `wss://<hub>/node/stream?id=…` with its client certificate and serves the stream
  on that connection. One TCP/TLS connection per stream gives each its own flow control (a busy
  IDE can't stall agent events) without a multiplexer; only the node the stream was asked of can
  take it.
- **Heartbeat** every 10 s with load (running sessions, containers, CPU/memory) and
  capabilities (container runtime, adapters installed, max sessions, labels like `gpu`). Three
  missed heartbeats = **offline**.
- **Versions:** hello carries the binary version and protocol version; the hub refuses
  incompatible nodes with a clear message (the self-update, #125, keeps them in step).

## 5. Enrollment and identity (#147)

- An admin creates an enrollment token on the hub (`ade node token [--name …]`, API
  `POST /api/nodes/tokens`): single use, 15 minutes, shown once. The token contains the pin (SHA-256
  of the public key) of the hub listener's certificate: `ade_node_<secret>.<pin>`.
- On the node: `ade node enroll https://hub:7444 --token …` checks that the hub's certificate
  has the pinned key (or is publicly valid for its name) **before** it sends the token, creates a
  key pair and sends a CSR; the hub's node CA (`data_dir/nodes-ca`, separate from the TLS CA of
  the remote listener) signs a client certificate (`CN=node:<id>`, 90 days). The node keeps key,
  certificate and the pin in `data_dir/node` (0600). Renewal over the connection follows.
- The hub stores nodes (`nodes`: id, name, state, the serial of the one accepted certificate,
  capabilities, last seen). `ade node revoke` refuses the certificate on every connect and ends
  the connection; `ade node drain` marks a node for no new work.
- Implemented in #147 (`internal/cluster`): enrollment, the connection with hello (capabilities)
  and heartbeats (load), offline after three missed heartbeats, reconnect with backoff, drain and
  revoke. The connection carries JSON control messages for now; the multiplexed streams come with
  the first RPCs (#148).

## 6. Workspaces, sessions, IDE, delivery

- **Placement (#151):** when a workspace is created, the scheduler picks a node by labels
  (`.ade/project.yaml` `nodes: { labels: [...] }`, run or user override), capacity
  (`max_sessions`, free resources from the heartbeat) and spread; the workspace is bound to that
  node for its life. No capacity → the request waits in a queue (like `limited`), visible in the
  dashboard.
- **Repository mirrors (#150):** the node clones from a mirror it keeps per project
  (`<data_dir>/repos/<project>.git`), fetched from the project's remote with the **user's SCM
  token** sent for that operation. Projects that only exist as a local path on the hub can't run
  on other nodes (the hub's local node only).
- **Delivery (#150):** collect, push and pull request happen **on the node** (it has the
  workspace and the mirror); "merge into the local repository" only for the hub's local node.
  The hub keeps orchestrating (gates, auto-merge) and recording.
- **Sessions (#148):** the hub sends `agent.Start` to the node with the resolved settings; the
  node runs the agent exactly as today and streams events to the hub, which stores them and
  fans them out (the event hub with replay, `internal/agent/hub.go`, stays on the hub; the node
  buffers events until the hub acknowledges them, so nothing is lost while offline).
- **IDE (#149):** the browser keeps talking to the hub's gateway (`ws-<id>.<hub>`); the
  gateway opens an IDE stream to the node, which proxies it to its openvscode-server. Tickets
  and the user re-check (#145) stay on the hub.

## 7. Credentials

- Per-user and project secrets (ADR-038) stay encrypted on the hub. For a session the hub
  sends the resolved credentials to the node **with the start request**, the node keeps them in
  memory only and passes them to its egress proxy through the control API, as today. They are
  never written to the node's disk or logs.
- SCM tokens for fetch/push go with the single delivery request.
- A node can only ask for nothing: credentials only flow hub → node for work the hub started.

## 8. Failure model

| Situation | Behaviour |
|---|---|
| Node offline | Its workspaces and sessions show "node unreachable"; runs on it wait (status like `limited`, reason "node offline"); new work goes elsewhere if allowed by the placement |
| Node back | Reconnect, replay of buffered events, the hub reconciles session states (running/ended) like after a daemon restart (`internal/agent/orphans.go`) |
| Node restarted | Sessions end as `interrupted` (as today) and can be resumed |
| Node lost for good | An admin removes it; its workspaces are marked lost; runs fail with a clear reason and can be retried on another node only from scratch |
| Hub restarted | Nodes reconnect; running sessions on nodes continue, their events wait in the node buffer |

## 9. Security

New trust boundary: **hub ↔ node**. See the threat model (§4.8).

- Nodes are trusted to execute the work given to them, not with the data of other nodes: the
  hub only sends a node what belongs to the workspaces placed on it.
- A **compromised node** can read the credentials of sessions running on it and the code of its
  workspaces; it can't impersonate users, approve gates or reach other nodes. Mitigations:
  short-lived per-session credentials, mTLS with revocation, audit of every node action,
  labels to keep sensitive projects on dedicated nodes.
- **Hub impersonation:** the node pins the hub at join and refuses other certificates.
- The node listens on no network port (outbound only); its egress proxies stay as today.

## 10. Rollout

1. Interfaces for the four node-side modules with the local implementation; `--role all`
   unchanged (refactoring, no behaviour change).
2. #147 node role, enrollment, connection, heartbeat; nodes page (#152) read-only.
3. #148 workspaces and sessions on nodes (event streaming, PTY); #150 mirrors and delivery.
4. #149 IDE through the hub gateway.
5. #151 scheduling with labels, capacity and queue.
6. #171 Kubernetes: a node implementation that runs sandboxes as pods.

## 11. Open questions

- ~~Multiplexer~~: decided in ADR-049 – RPCs on the control connection, one dialed-back
  connection per byte stream.
- Whether nodes compute risk and checks locally (saves transfer) or the hub fetches the diff.
- Limits per user across nodes (budgets are global already, M15).
