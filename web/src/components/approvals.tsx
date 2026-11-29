import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { Link } from "react-router";
import {
  accounts,
  api,
  type Approval,
  type ApprovalDecision,
  type ApprovalStatus,
  type BudgetApprovalDetail,
  type EgressApprovalDetail,
  type GateApprovalDetail,
  type ToolApprovalDetail,
} from "../api";
import { errorMessage, formatTime, formatUSD } from "../format";
import { usePendingApprovals } from "../hooks/usePendingApprovals";
import { ArtifactView } from "./runs";
import { SensitiveNotice } from "./review";
import { Badge, Notice, RiskBadge } from "./ui";

const statusLabels: Record<ApprovalStatus, string> = {
  pending: "pending",
  approved: "allowed",
  denied: "denied",
  expired: "expired",
  canceled: "canceled",
};

const decisionLabels: Record<ApprovalDecision, string> = {
  allow: "allowed once",
  allow_workspace: "allowed for the workspace",
  allow_project: "allowed for the project",
  deny: "denied",
};

export function ApprovalStatusBadge({ a }: { a: Approval }) {
  const tone = a.status === "approved" ? "ok" : a.status === "pending" ? "warn" : a.status === "denied" ? "bad" : "neutral";
  const label =
    a.status === "approved" && a.decided_by === "policy"
      ? "approved by policy"
      : a.status === "approved" && a.decision && a.kind === "egress"
        ? decisionLabels[a.decision]
        : statusLabels[a.status];
  return <Badge tone={tone}>{label}</Badge>;
}

/** Remaining time until expiry, updated every second. */
function Remaining({ until }: { until: string }) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, []);
  const s = Math.max(0, Math.round((new Date(until).getTime() - now) / 1000));
  const text =
    s >= 3600 ? `${Math.floor(s / 3600)} h ${Math.floor((s % 3600) / 60)} min left` : `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")} min left`;
  return (
    <span className="muted" title={`expires at ${formatTime(until)}, then it counts as denied`}>
      {text}
    </span>
  );
}

/** Why the auto_merge policy approved the gate – or why not. */
function AutoMergeNote({ decision }: { decision: NonNullable<GateApprovalDetail["auto_merge"]> }) {
  if (decision.eligible) {
    return (
      <p className="hint">
        <Badge tone="ok">auto-merge</Badge> Approved by the project's <code>auto_merge</code> policy: {decision.held?.join(" · ")}. ADE merges the pull
        request once its checks are green.
      </p>
    );
  }
  return (
    <p className="hint">
      <Badge tone="neutral">auto-merge</Badge> Not merged automatically: {decision.missing?.join(" · ")}.
    </p>
  );
}

/** Key facts of a gate in one line; each part only if known. */
function GateFacts({ gate, workspaceId }: { gate: GateApprovalDetail; workspaceId: string }) {
  const verdictTone = gate.verdict?.value === "approve" ? "ok" : gate.verdict?.value === "changes" ? "bad" : "neutral";
  return (
    <div className="gatefacts">
      {gate.risk && <RiskBadge risk={gate.risk} />}
      {gate.checks && (
        <span title={gate.checks.failed?.length ? `failed: ${gate.checks.failed.join(", ")}` : undefined}>
          checks{" "}
          <Badge tone={gate.checks.passed && !gate.checks.stale ? "ok" : gate.checks.passed ? "warn" : "bad"}>
            {gate.checks.passed ? `${gate.checks.total} passed` : `${gate.checks.failed?.length ?? 0} of ${gate.checks.total} failed`}
            {gate.checks.stale ? " · changed since" : ""}
          </Badge>
        </span>
      )}
      {gate.verdict && (
        <span title={`${gate.verdict.artifact} (step ${gate.verdict.step})`}>
          review <Badge tone={verdictTone}>{gate.verdict.value}</Badge>
        </span>
      )}
      {gate.tests && (
        <span title={`${gate.tests.artifact} (step ${gate.tests.step})`}>
          tests <Badge tone={gate.tests.failed === 0 ? "ok" : "bad"}>{gate.tests.passed} passed / {gate.tests.failed} failed</Badge>
        </span>
      )}
      {gate.diff && (
        <span>
          {gate.diff.files} {gate.diff.files === 1 ? "file" : "files"} <span className="add">+{gate.diff.additions}</span>{" "}
          <span className="del">−{gate.diff.deletions}</span>
        </span>
      )}
      {gate.pass && gate.max_passes ? <span>pass {gate.pass} of {gate.max_passes}</span> : null}
      {gate.cost_usd !== undefined && (
        <span>
          {formatUSD(gate.cost_usd)}
          {gate.budget_usd ? ` of ${formatUSD(gate.budget_usd)}` : ""}
        </span>
      )}
      <Link to={`/workspaces/${workspaceId}`}>Open diff</Link>
    </div>
  );
}

/** Artifacts a gate shows inline (open while pending, collapsed in the history). */
function GateArtifacts({ gate, pending }: { gate: GateApprovalDetail; pending: boolean }) {
  if (!gate.show?.length) return null;
  return (
    <>
      {gate.show.map((s) => {
        const body = (
          <div className="gateartifact">
            <ArtifactView runId={gate.run_id} name={s.name} iteration={s.iteration} />
          </div>
        );
        const title = `${s.name} (step ${s.step}${s.iteration > 1 ? `, pass ${s.iteration}` : ""})`;
        return pending ? (
          <section key={s.name}>
            <h4 className="mono">{title}</h4>
            {body}
          </section>
        ) : (
          <details key={s.name}>
            <summary className="muted mono">{title}</summary>
            {body}
          </details>
        );
      })}
    </>
  );
}

function str(v: unknown): string {
  return typeof v === "string" ? v : "";
}

/** Content of a tool call: command, file, change or the raw input. */
function ToolInput({ d }: { d: ToolApprovalDetail }) {
  const i = d.input ?? {};
  if (d.tool === "Bash") {
    return (
      <>
        <pre className="approvalcode">{str(i.command)}</pre>
        {str(i.description) && <p className="hint">{str(i.description)}</p>}
      </>
    );
  }
  const path = str(i.file_path) || str(i.notebook_path);
  if (d.tool === "Edit" && path) {
    return (
      <>
        <p className="mono wrap">{path}</p>
        <pre className="approvalcode del">{str(i.old_string)}</pre>
        <pre className="approvalcode add">{str(i.new_string)}</pre>
      </>
    );
  }
  if (d.tool === "Write" && path) {
    return (
      <>
        <p className="mono wrap">{path}</p>
        <pre className="approvalcode">{str(i.content).slice(0, 4000)}</pre>
      </>
    );
  }
  return <pre className="approvalcode">{JSON.stringify(i, null, 2)}</pre>;
}

/** An approval with its content and – while pending – the actions. */
export function ApprovalCard({ a, showContext = true }: { a: Approval; showContext?: boolean }) {
  const qc = useQueryClient();
  const [reason, setReason] = useState("");
  const decide = useMutation({
    mutationFn: (d: ApprovalDecision | "override") =>
      d === "override" ? api.decideApproval(a.id, "allow", reason || undefined, true) : api.decideApproval(a.id, d, reason || undefined),
    onSettled: () => void qc.invalidateQueries({ queryKey: ["approvals"] }),
  });
  const me = useQuery({ queryKey: ["me"], queryFn: accounts.me, staleTime: 60_000 });
  const pending = a.status === "pending";
  const tool = a.kind === "tool" ? (a.detail as ToolApprovalDetail) : undefined;
  const egress = a.kind === "egress" ? (a.detail as EgressApprovalDetail) : undefined;
  const budget = a.kind === "budget" ? (a.detail as BudgetApprovalDetail) : undefined;
  const gate = a.kind === "gate" ? (a.detail as GateApprovalDetail) : undefined;
  // Four-eyes rule (#169): the run's starter can't approve its gates.
  const ownGate = !!gate?.require_other_user && !!gate.started_by && gate.started_by === me.data?.user?.name;
  // Gate with on_deny: denying sends the run back with the reason.
  const back = gate?.on_deny;
  const kindLabel = egress ? "Network" : budget ? "Budget" : gate ? "Factory" : (tool?.tool ?? "Tool");

  return (
    <li className={`card approval ${pending ? "pending" : ""}`}>
      <div className="cardtitle">
        <Badge tone={egress ? "busy" : budget || gate ? "warn" : "neutral"}>{kindLabel}</Badge>
        <strong className="approvaltitle">
          {egress ? (
            <>
              Agent wants to reach <code>{a.title}</code>
            </>
          ) : (
            a.title
          )}
        </strong>
        <ApprovalStatusBadge a={a} />
        {pending ? <Remaining until={a.expires_at} /> : <span className="muted">{formatTime(a.decided_at ?? a.created_at)}</span>}
      </div>
      {showContext && (
        <div className="meta">
          {a.sandbox ? "sandbox" : "local"} · workspace{" "}
          <Link to={`/workspaces/${a.workspace_id}`} className="mono">
            {a.workspace_id}
          </Link>
          {a.session_id && (
            <>
              {" "}
              · session{" "}
              <Link to={`/sessions/${a.session_id}`} className="mono">
                {a.session_id}
              </Link>
            </>
          )}{" "}
          · {formatTime(a.created_at)}
        </div>
      )}
      {tool && pending && <ToolInput d={tool} />}
      {tool && !pending && (
        <details>
          <summary className="muted">Input</summary>
          <ToolInput d={tool} />
        </details>
      )}
      {budget && (
        <p className="hint">
          {budgetScopeText(budget)}: {formatUSD(budget.spent_usd)} of {formatUSD(budget.limit_usd)}. The agent is paused.
          {(budget.scope === "user_daily" || budget.scope === "user_monthly") && pending && " Only an admin can raise a user's budget."}
          {pending && ` “Raise budget” allows another ${formatUSD(budget.step_usd)} and resumes it.`}
        </p>
      )}
      {gate && <GateFacts gate={gate} workspaceId={a.workspace_id} />}
      {gate?.require_other_user && gate.started_by && pending && (
        <p className="hint">
          Four-eyes rule: someone other than {ownGate ? "you" : gate.started_by} (who started the run) must approve this gate.
        </p>
      )}
      {gate?.auto_merge && <AutoMergeNote decision={gate.auto_merge} />}
      {gate?.sensitive?.length ? <SensitiveNotice paths={gate.sensitive} /> : null}
      {gate?.unattended && (
        <p className="hint">
          Run <Link to={`/runs/${gate.run_id}`} className="mono">{gate.run_id}</Link> wants to open a pull request without a gate and changed the
          files named above. Check the diff in the{" "}
          <Link to={`/workspaces/${a.workspace_id}`}>workspace</Link> first.
          {pending && " Approving pushes and opens the PR, denying cancels the run."}
        </p>
      )}
      {gate && !gate.unattended && (
        <p className="hint">
          Run <Link to={`/runs/${gate.run_id}`} className="mono">{gate.run_id}</Link> waits before step <code>{gate.step}</code>.
          {(() => {
            const shown = new Set(gate.show?.map((x) => x.name));
            const rest = gate.artifacts?.filter((n) => !shown.has(n)) ?? [];
            return rest.length ? <> More in the run view: {rest.map((n) => <code key={n}>{n} </code>)}</> : null;
          })()}
          {gate.iteration && gate.max_iterations ? ` · pass ${gate.iteration} of at most ${gate.max_iterations}.` : ""}
          {pending &&
            (back ? (
              <>
                {" "}
                Approving continues the run, a note goes to the next role. “Back to {back}” jumps back with your reason as feedback –
                the reason is required for that.
              </>
            ) : (
              " A note in the reason field goes to the next role; denying cancels the run."
            ))}
        </p>
      )}
      {gate && !gate.unattended && <GateArtifacts gate={gate} pending={pending} />}
      {!pending && a.reason && <p className="hint">Reason: {a.reason}</p>}
      {pending && (
        <>
          <div className="inline-form approvalactions">
            <input
              placeholder={
                back ? `Note to the next role – or feedback for ${back} (required when sending back)` : tool || gate ? "Reason / note to the agent (optional)" : "Reason (optional)"
              }
              value={reason}
              onChange={(e) => setReason(e.target.value)}
              aria-label="Reason"
            />
            {ownGate ? (
              <>
                <button type="button" className="primary" disabled title="The project requires someone else to approve the gates of your runs">
                  Approve
                </button>
                {me.data?.admin && (
                  <button
                    type="button"
                    disabled={decide.isPending}
                    onClick={() => window.confirm("You started this run. Approve its gate anyway? This is logged.") && decide.mutate("override")}
                  >
                    Approve anyway
                  </button>
                )}
              </>
            ) : tool || budget || gate ? (
              <button type="button" className="primary" disabled={decide.isPending} onClick={() => decide.mutate("allow")}>
                {budget ? "Raise budget" : gate ? "Approve" : "Allow"}
              </button>
            ) : (
              <>
                <button type="button" disabled={decide.isPending} onClick={() => decide.mutate("allow")} title="Only the waiting requests">
                  Once
                </button>
                <button
                  type="button"
                  disabled={decide.isPending}
                  onClick={() => decide.mutate("allow_workspace")}
                  title="Allow the target for this workspace"
                >
                  For this workspace
                </button>
                <button
                  type="button"
                  className="primary"
                  disabled={decide.isPending}
                  onClick={() => decide.mutate("allow_project")}
                  title="Allow the target for all workspaces of the project"
                >
                  Always (project)
                </button>
              </>
            )}
            <button
              type="button"
              className="danger"
              disabled={decide.isPending || (!!back && !reason.trim())}
              title={back && !reason.trim() ? "Enter a reason first – it goes back as feedback" : undefined}
              onClick={() => decide.mutate("deny")}
            >
              {back ? `Back to ${back}` : "Deny"}
            </button>
          </div>
          {decide.isError && <Notice tone="bad">{errorMessage(decide.error)}</Notice>}
        </>
      )}
    </li>
  );
}

/** Pending approvals of a session (session view). */
export function SessionApprovals({ sessionId }: { sessionId: string }) {
  const q = usePendingApprovals();
  const mine = (q.data ?? []).filter((a) => a.session_id === sessionId);
  if (!mine.length) return null;
  return (
    <div className="sessionapprovals">
      <Notice tone="warn" title="The agent is waiting for an approval">
        {mine.some((a) => a.kind === "budget")
          ? "Raise the budget so the agent continues, or deny to end it."
          : "Allow or deny – the agent continues afterwards."}
      </Notice>
      <ul className="approvals">
        {mine.map((a) => (
          <ApprovalCard key={a.id} a={a} showContext={false} />
        ))}
      </ul>
    </div>
  );
}

function notificationsSupported(): boolean {
  return typeof window !== "undefined" && "Notification" in window;
}

/**
 * Number of pending approvals for the navigation; sets the tab title and reports new approvals as
 * browser notifications (if the user agreed and the tab is not in the foreground).
 */
export function ApprovalsNavBadge() {
  const q = usePendingApprovals();
  const seen = useRef<Set<string> | null>(null);
  const n = q.data?.length ?? 0;

  useEffect(() => {
    document.title = n > 0 ? `(${n}) ADE` : "ADE";
  }, [n]);

  useEffect(() => {
    if (!q.data) return;
    const ids = new Set(q.data.map((a) => a.id));
    const before = seen.current;
    seen.current = ids;
    if (!before || !notificationsSupported() || Notification.permission !== "granted" || !document.hidden) return;
    for (const a of q.data) {
      if (before.has(a.id)) continue;
      const n = new Notification("ADE: approval needed", {
        body: a.kind === "egress" ? `Agent wants to reach ${a.title}` : a.kind === "budget" ? `Agent paused: ${a.title}` : a.title,
        tag: `ade-approval-${a.id}`,
      });
      n.onclick = () => {
        window.focus();
        window.location.assign("/approvals");
      };
    }
  }, [q.data]);

  if (!n) return null;
  return (
    <span className="navbadge" aria-label={`${n} pending approvals`}>
      {n}
    </span>
  );
}

/** Switch for browser notifications. */
export function NotificationToggle() {
  const [perm, setPerm] = useState(() => (notificationsSupported() ? Notification.permission : "denied"));
  if (!notificationsSupported()) return null;
  if (perm === "granted") return <span className="muted">Notifications active</span>;
  if (perm === "denied") return <span className="muted">Notifications blocked in the browser</span>;
  return (
    <button type="button" onClick={() => void Notification.requestPermission().then(setPerm)}>
      Enable notifications
    </button>
  );
}

function budgetScopeText(b: BudgetApprovalDetail): string {
  switch (b.scope) {
    case "monthly":
      return "Monthly costs of the project";
    case "user_daily":
      return `Costs of ${b.user ?? "the user"} today`;
    case "user_monthly":
      return `Costs of ${b.user ?? "the user"} this month`;
    default:
      return "Costs of the session";
  }
}
