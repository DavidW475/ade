import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { api, fetchSession, isBusy, type ProjectConfig, type Workspace } from "../api";
import { CredentialsPanel } from "../components/credentials";
import { SessionTable, StartAgent } from "../components/agents";
import { SandboxBadge, SandboxToggle } from "../components/sandbox";
import { sandboxDefault, useSandboxInfo } from "../sandbox";
import { useSessions } from "../sessions";
import { Badge, LineStats, Notice, PRStateBadge, WorkspaceStatusBadge } from "../components/ui";
import { errorMessage, formatTime, formatUSD, shortCommit } from "../format";
import { MonthlyBudget, UsageAmount } from "../components/usage";
import { useUsage } from "../hooks/useUsage";
import { RunTable, StartRun } from "../components/runs";
import { useRuns } from "../runs";
import { TriggerList } from "../components/triggers";

export function ProjectPage() {
  const { id = "" } = useParams();
  const project = useQuery({ queryKey: ["project", id], queryFn: () => api.project(id) });
  const workspaces = useQuery({
    queryKey: ["workspaces", id],
    queryFn: () => api.workspaces(id),
    enabled: project.isSuccess,
    refetchInterval: (q) => (q.state.data?.some((w) => isBusy(w.status)) ? 1500 : 10_000),
  });

  const sessions = useSessions({ project_id: id, limit: 50 });
  const runs = useRuns({ project_id: id, limit: 20 });
  const usage = useUsage(id);

  if (project.isPending) return <p className="muted">Loading project …</p>;
  if (project.isError) return <Notice tone="bad">{errorMessage(project.error)}</Notice>;
  const p = project.data;

  return (
    <>
      <div className="crumbs">
        <Link to="/">Projects</Link> / {p.name}
      </div>
      <div className="pagehead">
        <h1>{p.name}</h1>
        <RemoveProject projectId={p.id} name={p.name} workspaceCount={workspaces.data?.length ?? 0} />
      </div>

      <dl className="facts panel">
        <dt>Repository</dt>
        <dd className="mono">{p.repo_path}</dd>
        <dt>Base branch</dt>
        <dd>
          <code>{p.base_branch}</code>
          {p.config.base_branch && <span className="muted"> (from .ade/project.yaml)</span>}
        </dd>
        {p.config.adapter && (
          <>
            <dt>Adapter</dt>
            <dd>{p.config.adapter}</dd>
          </>
        )}
        <dt>Costs</dt>
        <dd>
          <UsageAmount total={usage.data?.month} empty="$0.00" /> <span className="muted">this month</span>
          {usage.data && usage.data.total.count > usage.data.month.count && (
            <span className="muted">
              {" "}
              · total <UsageAmount total={usage.data.total} />
            </span>
          )}
          {p.config.budget?.session_usd ? <span className="muted"> · budget per session {formatUSD(p.config.budget.session_usd)}</span> : null}
          <MonthlyBudget spent={usage.data?.month.cost_usd ?? 0} budget={p.config.budget?.monthly_usd} />
        </dd>
        <dt>Setup</dt>
        <dd>
          {p.config.setup?.length ? (
            <ul className="plain mono">
              {p.config.setup.map((c, i) => (
                <li key={i}>{c}</li>
              ))}
            </ul>
          ) : (
            <span className="muted">no commands</span>
          )}
        </dd>
      </dl>

      {p.warnings?.map((w) => (
        <Notice key={w} tone="warn">
          {w}
        </Notice>
      ))}
      {p.config_error && (
        <Notice tone="bad" title="Project configuration invalid">
          <code>{p.config_error}</code>
          <p>New workspaces can only be created after it is fixed.</p>
        </Notice>
      )}

      {p.config.auto_merge?.enabled && <AutoMergePanel policy={p.config.auto_merge} />}
      <MembersPanel projectId={p.id} />

      <div className="sectionhead">
        <h2>Factory runs</h2>
        <StartRun projectId={p.id} disabled={!!p.config_error} />
      </div>
      {runs.data?.length ? (
        <RunTable runs={runs.data} />
      ) : (
        <div className="empty">
          <p>No runs yet.</p>
          <p className="muted">
            A run executes several role agents one after another – the factory <code>feature</code> ships with ADE, own ones live in{" "}
            <code>.ade/factories/</code>.
          </p>
        </div>
      )}

      <div className="sectionhead">
        <h2>Triggers</h2>
      </div>
      <TriggerList projectId={p.id} />

      <div className="sectionhead">
        <h2>Agents</h2>
        <StartAgent projectId={p.id} defaultAdapter={p.config.adapter} disabled={!!p.config_error} />
      </div>
      {sessions.data?.length ? (
        <SessionTable sessions={sessions.data} />
      ) : (
        <div className="empty">
          <p>No agents yet.</p>
          <p className="muted">An agent works in its own workspace; you watch it live and take over the result later.</p>
        </div>
      )}

      <div className="sectionhead">
        <h2>Workspaces</h2>
        <CreateWorkspace projectId={p.id} defaultBranch={p.base_branch} disabled={!!p.config_error} />
      </div>

      {workspaces.isPending ? (
        <p className="muted">Loading workspaces …</p>
      ) : workspaces.isError ? (
        <Notice tone="bad">{errorMessage(workspaces.error)}</Notice>
      ) : workspaces.data.length === 0 ? (
        <div className="empty">
          <p>No workspaces yet.</p>
          <p className="muted">A workspace is a separate working copy on its own branch – the repository stays untouched.</p>
        </div>
      ) : (
        <WorkspaceTable workspaces={workspaces.data} projectId={p.id} />
      )}
    </>
  );
}

function WorkspaceTable({ workspaces, projectId }: { workspaces: Workspace[]; projectId: string }) {
  return (
    <div className="tablewrap">
      <table>
        <thead>
          <tr>
            <th>Workspace</th>
            <th>Status</th>
            <th>Base</th>
            <th>Changes</th>
            <th>Created</th>
            <th aria-label="Actions" />
          </tr>
        </thead>
        <tbody>
          {workspaces.map((w) => (
            <tr key={w.id}>
              <td>
                <Link to={`/workspaces/${w.id}`} className="mono">
                  {w.branch}
                </Link>
                {w.created_by && <span className="muted"> · {w.created_by}</span>}
              </td>
              <td>
                <WorkspaceStatusBadge status={w.status} /> <SandboxBadge workspace={w} /> <PRStateBadge pr={w} />
              </td>
              <td className="mono muted">
                {w.base_branch} @ {shortCommit(w.base_commit)}
              </td>
              <td>
                {w.changes ? (
                  w.changes.files === 0 ? (
                    <span className="muted">none</span>
                  ) : (
                    <>
                      {w.changes.files} {w.changes.files === 1 ? "file" : "files"}{" "}
                      <LineStats additions={w.changes.additions} deletions={w.changes.deletions} />
                    </>
                  )
                ) : (
                  <span className="muted">–</span>
                )}
              </td>
              <td className="muted">{formatTime(w.created_at)}</td>
              <td className="actions">
                <DeleteWorkspace workspace={w} projectId={projectId} />
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function CreateWorkspace({ projectId, defaultBranch, disabled }: { projectId: string; defaultBranch: string; disabled: boolean }) {
  const qc = useQueryClient();
  const [branch, setBranch] = useState("");
  const sandboxInfo = useSandboxInfo();
  const [sandboxChoice, setSandbox] = useState<boolean | null>(null);
  const sandbox = sandboxChoice ?? sandboxDefault(sandboxInfo.data);
  const create = useMutation({
    mutationFn: () =>
      api.createWorkspace(projectId, { base_branch: branch.trim() || undefined, sandbox: sandbox && !!sandboxInfo.data?.available }),
    onSuccess: () => {
      setBranch("");
      void qc.invalidateQueries({ queryKey: ["workspaces", projectId] });
    },
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    create.mutate();
  };
  return (
    <div>
      <form className="inline-form compact" onSubmit={submit}>
        <input
          aria-label="Base branch"
          className="mono"
          placeholder={defaultBranch}
          value={branch}
          onChange={(e) => setBranch(e.target.value)}
          spellCheck={false}
        />
        <button type="submit" className="primary" disabled={disabled || create.isPending}>
          {create.isPending ? "Creating …" : "Create workspace"}
        </button>
        <SandboxToggle id="cw-sandbox" checked={sandbox} onChange={setSandbox} info={sandboxInfo.data} />
      </form>
      {create.isError && <Notice tone="bad">{errorMessage(create.error)}</Notice>}
    </div>
  );
}

function DeleteWorkspace({ workspace: w, projectId }: { workspace: Workspace; projectId: string }) {
  const qc = useQueryClient();
  const del = useMutation({
    mutationFn: () => api.deleteWorkspace(w.id),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["workspaces", projectId] }),
  });
  const onClick = () => {
    const changes = w.changes?.files ? `\n\nCaution: ${w.changes.files} changed file(s) will be lost.` : "";
    if (window.confirm(`Delete workspace ${w.branch}?${changes}`)) del.mutate();
  };
  return (
    <button type="button" className="danger small" onClick={onClick} disabled={del.isPending} title={del.isError ? errorMessage(del.error) : undefined}>
      {del.isPending ? "Deleting …" : del.isError ? "Error – again" : "Delete"}
    </button>
  );
}

function RemoveProject({ projectId, name, workspaceCount }: { projectId: string; name: string; workspaceCount: number }) {
  const qc = useQueryClient();
  const navigate = useNavigate();
  const remove = useMutation({
    mutationFn: () => api.removeProject(projectId, workspaceCount > 0),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["projects"] });
      void navigate("/");
    },
  });
  const onClick = () => {
    const extra = workspaceCount > 0 ? `\n\nThis deletes ${workspaceCount} workspace(s).` : "";
    if (window.confirm(`Unregister project “${name}”? The repository stays unchanged.${extra}`)) remove.mutate();
  };
  return (
    <div>
      <button type="button" className="danger" onClick={onClick} disabled={remove.isPending}>
        Unregister project
      </button>
      {remove.isError && <Notice tone="bad">{errorMessage(remove.error)}</Notice>}
    </div>
  );
}

/** Auto-merge policy of the project and the daemon-wide pause. */
function AutoMergePanel({ policy }: { policy: NonNullable<ProjectConfig["auto_merge"]> }) {
  const qc = useQueryClient();
  const state = useQuery({ queryKey: ["auto-merge"], queryFn: api.autoMerge });
  const toggle = useMutation({
    mutationFn: (paused: boolean) => api.setAutoMergePaused(paused),
    onSuccess: (s) => qc.setQueryData(["auto-merge"], s),
  });
  const s = state.data;
  const active = s?.allowed && !s.paused;
  const req = [
    `risk at most ${policy.max_risk}`,
    policy.require.checks !== false && "checks passed",
    policy.require.ci !== false && "PR checks green",
    policy.require.review && `${policy.require.review}`,
    policy.factories?.length && `factories ${policy.factories.join(", ")}`,
  ].filter(Boolean);
  return (
    <section className="panel">
      <div className="sectionhead">
        <h2>
          Auto-merge <Badge tone={active ? "ok" : "warn"}>{!s ? "…" : !s.allowed ? "off in config.yaml" : s.paused ? "paused" : "active"}</Badge>
        </h2>
        {s?.allowed && (
          <button type="button" disabled={toggle.isPending} onClick={() => toggle.mutate(!s.paused)}>
            {s.paused ? "Resume auto-merge" : "Pause auto-merge"}
          </button>
        )}
      </div>
      <p className="hint">
        Factory runs are merged without a human when: {req.join(" · ")} (strategy {policy.strategy || "merge"}). Changes to workflows, CI files and{" "}
        <code>.ade/</code> are never merged automatically. The pause applies to all projects.
      </p>
      {toggle.isError && <Notice tone="bad">{errorMessage(toggle.error)}</Notice>}
    </section>
  );
}

/** Members of the project (user accounts, M15): who may read, work or maintain. */
function MembersPanel({ projectId }: { projectId: string }) {
  const qc = useQueryClient();
  const session = useQuery({ queryKey: ["session"], queryFn: fetchSession });
  const members = useQuery({
    queryKey: ["members", projectId],
    queryFn: () => api.members(projectId),
    enabled: !!session.data?.accounts,
  });
  const [user, setUser] = useState("");
  const [role, setRole] = useState("developer");
  const refresh = () => void qc.invalidateQueries({ queryKey: ["members", projectId] });
  const set = useMutation({ mutationFn: (a: { user: string; role: string }) => api.setMember(projectId, a.user, a.role), onSuccess: refresh });
  const remove = useMutation({ mutationFn: (u: string) => api.removeMember(projectId, u), onSuccess: refresh });
  if (!session.data?.accounts) return null;
  return (
    <section className="panel">
      <div className="sectionhead">
        <h2>Members</h2>
        <Link to={`/audit?project=${encodeURIComponent(projectId)}`}>Audit log</Link>
      </div>
      <p className="hint">Maintainers deliver and approve gates, developers work in workspaces and runs, viewers only read. Admins see every project.</p>
      {members.data && members.data.length > 0 && (
        <div className="tablewrap">
          <table>
            <tbody>
              {members.data.map((m) => (
                <tr key={m.user_id}>
                  <td>{m.user_name}</td>
                  <td>
                    <select value={m.role} onChange={(e) => set.mutate({ user: m.user_name, role: e.target.value })} aria-label={`Role of ${m.user_name}`}>
                      <option value="maintainer">maintainer</option>
                      <option value="developer">developer</option>
                      <option value="viewer">viewer</option>
                    </select>
                  </td>
                  <td>
                    <button type="button" className="link" onClick={() => remove.mutate(m.user_name)}>
                      remove
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <form
        className="inline"
        onSubmit={(e) => {
          e.preventDefault();
          set.mutate({ user, role }, { onSuccess: () => setUser("") });
        }}
      >
        <input value={user} onChange={(e) => setUser(e.target.value)} placeholder="user name" required aria-label="User" />
        <select value={role} onChange={(e) => setRole(e.target.value)} aria-label="Role">
          <option value="maintainer">maintainer</option>
          <option value="developer">developer</option>
          <option value="viewer">viewer</option>
        </select>
        <button type="submit" disabled={!user || set.isPending}>
          Add member
        </button>
      </form>
      {(set.isError || remove.isError || members.isError) && <Notice tone="bad">{errorMessage(set.error ?? remove.error ?? members.error)}</Notice>}
      <CredentialsPanel
        owner={{ kind: "project", id: projectId }}
        hint="Keys and SCM tokens for everybody in this project who has none of their own (agents, push, pull requests). Maintainers set them."
      />
    </section>
  );
}

