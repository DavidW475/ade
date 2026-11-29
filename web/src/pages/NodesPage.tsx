import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import {
  ApiError,
  api,
  type ClusterNode,
  type NodeCapabilities,
  type NodeToken,
} from "../api";
import { Badge, Notice } from "../components/ui";
import { errorMessage, formatTime } from "../format";

/** Free disk below this (MiB) is a warning. */
const lowDiskMB = 5 * 1024;

/** Nodes of the hub (M16, #152): enroll, observe, drain, revoke. */
export function NodesPage() {
  const qc = useQueryClient();
  const nodes = useQuery({
    queryKey: ["nodes"],
    queryFn: api.nodes,
    refetchInterval: 5000,
    retry: false,
  });
  const refresh = () => void qc.invalidateQueries({ queryKey: ["nodes"] });
  const drain = useMutation({
    mutationFn: (a: { n: ClusterNode; draining: boolean }) =>
      api.drainNode(a.n.id, a.draining),
    onSuccess: refresh,
  });
  const revoke = useMutation({
    mutationFn: (n: ClusterNode) => api.revokeNode(n.id),
    onSuccess: refresh,
  });

  if (
    nodes.isError &&
    nodes.error instanceof ApiError &&
    nodes.error.status === 404
  ) {
    return (
      <>
        <div className="pagehead">
          <h1>Nodes</h1>
        </div>
        <Notice tone="info" title="This ADE accepts no nodes">
          Other machines can run work for this ADE as nodes. Enable the listener
          for them with <code>hub: {"{ listen: 0.0.0.0:7444 }"}</code> in{" "}
          <code>config.yaml</code> (needs <code>remote</code>) and restart – see
          the guide, “Nodes”.
        </Notice>
      </>
    );
  }
  return (
    <>
      <div className="pagehead">
        <h1>Nodes</h1>
      </div>
      <p className="hint pagehint">
        Machines that run work for this ADE. They connect outwards with a client
        certificate and report what they offer every 10 seconds. Running
        workspaces and agents on them follows with M16.
      </p>
      <EnrollForm />
      {nodes.isError && <Notice tone="bad">{errorMessage(nodes.error)}</Notice>}
      {(drain.isError || revoke.isError) && (
        <Notice tone="bad">{errorMessage(drain.error ?? revoke.error)}</Notice>
      )}
      {nodes.data && nodes.data.length === 0 && (
        <p className="muted">No nodes yet.</p>
      )}
      {nodes.data && nodes.data.length > 0 && (
        <div className="tablewrap">
          <table>
            <thead>
              <tr>
                <th>Node</th>
                <th>State</th>
                <th>Machine</th>
                <th>Load</th>
              </tr>
            </thead>
            <tbody>
              {nodes.data.map((n) => {
                const c = n.capabilities as Partial<NodeCapabilities>;
                return (
                  <tr key={n.id}>
                    <td>
                      <strong>{n.name}</strong>
                      {c.labels?.map((l) => (
                        <span key={l}>
                          {" "}
                          <Badge tone="neutral">{l}</Badge>
                        </span>
                      ))}
                      <div className="muted">
                        {c.version && `ADE ${c.version}`}
                      </div>
                      <div>
                        {n.status !== "revoked" && (
                          <>
                            <button
                              type="button"
                              className="link"
                              onClick={() =>
                                drain.mutate({
                                  n,
                                  draining: n.status !== "draining",
                                })
                              }
                            >
                              {n.status === "draining" ? "undrain" : "drain"}
                            </button>{" "}
                            <button
                              type="button"
                              className="link"
                              onClick={() =>
                                window.confirm(
                                  `Revoke node ${n.name}? Its certificate is refused from now on; it has to enroll again.`,
                                ) && revoke.mutate(n)
                              }
                            >
                              revoke
                            </button>
                          </>
                        )}
                      </div>
                    </td>
                    <td>
                      <NodeState n={n} />
                      <Warnings n={n} c={c} />
                    </td>
                    <td>
                      {c.os ? `${c.os}/${c.arch}` : "–"}
                      {c.cpus ? ` · ${c.cpus} CPUs` : ""}
                      {c.memory_mb ? ` · ${gb(c.memory_mb)} RAM` : ""}
                      <div className="muted">
                        {c.container_runtime ?? "no container runtime"}
                        {c.disk_free_mb !== undefined &&
                          ` · ${gb(c.disk_free_mb)} free`}
                      </div>
                      {c.agents && Object.keys(c.agents).length > 0 && (
                        <div className="muted">
                          {Object.entries(c.agents)
                            .map(
                              ([k, v]) => `${k} ${v.replace(/\s*\(.*\)$/, "")}`,
                            )
                            .join(" · ")}
                        </div>
                      )}
                    </td>
                    <td>
                      {n.online && n.load ? (
                        <>
                          {n.load.sessions} session(s)
                          {c.max_sessions ? ` of ${c.max_sessions}` : ""}
                          <div className="muted">
                            {n.load.load1 !== undefined &&
                              `load ${n.load.load1.toFixed(2)}`}
                            {n.load.mem_free_mb !== undefined &&
                              ` · ${gb(n.load.mem_free_mb)} RAM free`}
                          </div>
                        </>
                      ) : (
                        "–"
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}

function NodeState({ n }: { n: ClusterNode }) {
  if (n.status === "revoked") return <Badge tone="bad">revoked</Badge>;
  return (
    <>
      {n.online ? (
        <Badge tone="ok">online</Badge>
      ) : (
        <Badge tone="warn">offline</Badge>
      )}
      {n.status === "draining" && (
        <>
          {" "}
          <Badge tone="neutral">draining</Badge>
        </>
      )}
      {n.online && n.connected_at && (
        <div className="muted">since {formatTime(n.connected_at)}</div>
      )}
      {!n.online && (
        <div className="muted">
          last seen {n.last_seen ? formatTime(n.last_seen) : "never"}
        </div>
      )}
    </>
  );
}

function Warnings({ n, c }: { n: ClusterNode; c: Partial<NodeCapabilities> }) {
  const [now] = useState(() => Date.now());
  const w: string[] = [];
  if (
    n.status !== "revoked" &&
    c.disk_free_mb !== undefined &&
    c.disk_free_mb < lowDiskMB
  )
    w.push(`only ${gb(c.disk_free_mb)} disk free`);
  if (n.status !== "revoked" && c.os && !c.container_runtime)
    w.push("no container runtime: no sandboxes");
  const days = (new Date(n.cert_expires).getTime() - now) / 86_400_000;
  if (n.status !== "revoked" && days < 14)
    w.push(`certificate expires in ${Math.max(0, Math.round(days))} days`);
  if (!w.length) return null;
  return (
    <div className="hint" style={{ color: "var(--warn)" }}>
      {w.join(" · ")}
    </div>
  );
}

function gb(mb: number): string {
  return mb >= 1024 ? `${(mb / 1024).toFixed(1)} GB` : `${mb} MB`;
}

/** Creates a one-time enrollment token and shows the command for the new node. */
function EnrollForm() {
  const qc = useQueryClient();
  const [name, setName] = useState("");
  const [token, setToken] = useState<NodeToken | null>(null);
  const create = useMutation({
    mutationFn: () => api.nodeToken(name),
    onSuccess: (t) => {
      setToken(t);
      setName("");
      void qc.invalidateQueries({ queryKey: ["nodes"] });
    },
  });
  return (
    <>
      <form
        className="inline"
        onSubmit={(e) => {
          e.preventDefault();
          create.mutate();
        }}
      >
        <input
          value={name}
          onChange={(e) => setName(e.target.value)}
          placeholder="name of the new node (optional)"
          aria-label="Node name"
        />
        <button type="submit" className="primary" disabled={create.isPending}>
          Add a node
        </button>
      </form>
      {create.isError && (
        <Notice tone="bad">{errorMessage(create.error)}</Notice>
      )}
      {token && (
        <Notice
          tone="info"
          title="Run this on the new machine (once, valid 15 minutes)"
        >
          <pre className="mono">{token.command}</pre>
          <p className="hint">
            Then start it with <code>ade serve --role node</code> (or{" "}
            <code>ade install-service --role node</code>). The token is shown
            only now.
          </p>
        </Notice>
      )}
    </>
  );
}
