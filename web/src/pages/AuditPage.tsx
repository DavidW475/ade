import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Link, useSearchParams } from "react-router";
import { api, auditURL, type AuditEntry, type AuditQuery } from "../api";
import { Badge, Notice } from "../components/ui";
import { errorMessage, formatTime } from "../format";

const pageSize = 100;

/** The audit log (#144): admins see everything, maintainers their project (?project=ID). */
export function AuditPage() {
  const [params, setParams] = useSearchParams();
  const projectId = params.get("project") ?? "";
  const [actor, setActor] = useState(params.get("actor") ?? "");
  const [action, setAction] = useState(params.get("action") ?? "");
  const projects = useQuery({ queryKey: ["projects"], queryFn: api.projects });
  const names = new Map(projects.data?.map((p) => [p.id, p.name]));
  const q: AuditQuery = { project_id: projectId || undefined, actor: params.get("actor") || undefined, action: params.get("action") || undefined };
  const entries = useInfiniteQuery({
    queryKey: ["audit", q],
    queryFn: ({ pageParam }) => api.audit({ ...q, before: pageParam, limit: pageSize }),
    initialPageParam: undefined as number | undefined,
    getNextPageParam: (last) => (last.length === pageSize ? last.at(-1)?.id : undefined),
  });
  const apply = (next: Record<string, string>) => {
    const p = new URLSearchParams(params);
    for (const [k, v] of Object.entries(next)) {
      if (v) p.set(k, v);
      else p.delete(k);
    }
    setParams(p);
  };
  const rows = entries.data?.pages.flat() ?? [];
  return (
    <>
      <div className="pagehead">
        <h1>Audit log{projectId && names.get(projectId) ? ` – ${names.get(projectId)}` : ""}</h1>
        <a className="button" href={auditURL(q, "jsonl")} download>
          Export (JSON lines)
        </a>
      </div>
      <p className="hint pagehint">
        Who did what: logins, users and members, tokens and credentials (never their values), deliveries, approvals – also those of the auto-merge
        policy. Admins see everything, maintainers their projects. Entries are kept for <code>audit.retention</code> (default one year).
      </p>
      <form
        className="inline"
        onSubmit={(e) => {
          e.preventDefault();
          apply({ actor, action });
        }}
      >
        <select value={projectId} onChange={(e) => apply({ project: e.target.value })} aria-label="Project">
          <option value="">all projects</option>
          {projects.data?.map((p) => (
            <option key={p.id} value={p.id}>
              {p.name}
            </option>
          ))}
        </select>
        <input value={actor} onChange={(e) => setActor(e.target.value)} placeholder="user" aria-label="User" />
        <input value={action} onChange={(e) => setAction(e.target.value)} placeholder="action, e.g. workspace." aria-label="Action" />
        <button type="submit">Filter</button>
      </form>
      {entries.isError && <Notice tone="bad">{errorMessage(entries.error)}</Notice>}
      {entries.data && rows.length === 0 && <p className="muted">No entries.</p>}
      {rows.length > 0 && (
        <div className="tablewrap">
          <table>
            <thead>
              <tr>
                <th>Time</th>
                <th>Who</th>
                <th>Action</th>
                <th>Object</th>
                <th>Project</th>
                <th>Details</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((e) => (
                <tr key={e.id}>
                  <td>{formatTime(e.ts)}</td>
                  <td>
                    <Actor e={e} />
                    {e.ip && <div className="muted mono">{e.ip}</div>}
                  </td>
                  <td className="mono">{e.action}</td>
                  <td className="mono">{e.object || "–"}</td>
                  <td>{e.project_id ? <Link to={`/projects/${e.project_id}`}>{names.get(e.project_id) ?? e.project_id}</Link> : "–"}</td>
                  <td className="mono">{details(e)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {entries.hasNextPage && (
        <button type="button" onClick={() => void entries.fetchNextPage()} disabled={entries.isFetchingNextPage}>
          Older entries
        </button>
      )}
    </>
  );
}

function Actor({ e }: { e: AuditEntry }) {
  switch (e.actor_kind) {
    case "user":
      return <>{e.actor}</>;
    case "token":
      return (
        <>
          {e.actor} <Badge tone="neutral">token</Badge>
        </>
      );
    case "policy":
      return <Badge tone="ok">auto-merge policy</Badge>;
    case "owner":
      return <Badge tone="neutral">owner</Badge>;
    default:
      return <span className="muted">system</span>;
  }
}

function details(e: AuditEntry): string {
  if (!e.details) return "";
  return Object.entries(e.details)
    .map(([k, v]) => `${k}=${typeof v === "string" ? v : JSON.stringify(v)}`)
    .join(" ");
}
