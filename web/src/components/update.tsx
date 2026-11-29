import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { api, fetchHealth, type UpdateStatus } from "../api";
import { errorMessage } from "../format";
import { Modal, Notice } from "./ui";

const busy = (s?: UpdateStatus) =>
  s?.state === "running" || s?.state === "restarting";

/** Banner "Update available" in the header with the update dialog (#125). */
export function UpdateBanner() {
  const [open, setOpen] = useState(false);
  const qc = useQueryClient();
  const status = useQuery({
    queryKey: ["update"],
    queryFn: async () => {
      const prev = qc.getQueryData<UpdateStatus>(["update"]);
      const next = await api.updateStatus();
      // The new daemon answers: reload the dashboard for its frontend.
      if (
        prev?.state === "restarting" &&
        prev.target &&
        next.current === prev.target
      )
        window.location.reload();
      return next;
    },
    retry: false,
    refetchInterval: (q) => (busy(q.state.data) ? 1000 : 30 * 60_000),
  });
  const s = status.data;
  // While the daemon restarts the query fails and keeps the last answer.
  const restarting = s?.state === "restarting" ? (s.target ?? null) : null;

  // After the restart the daemon reports the new version: reload the dashboard.
  useEffect(() => {
    if (!restarting) return;
    const t = window.setInterval(() => {
      fetchHealth()
        .then((h) => {
          if (h.version === restarting) window.location.reload();
        })
        .catch(() => {
          // Still restarting.
        });
    }, 1000);
    return () => window.clearInterval(t);
  }, [restarting]);

  if (!s || (!s.available && !busy(s) && s.state !== "failed" && !restarting))
    return null;

  let label: string;
  if (restarting) label = `Restarting with ${restarting} …`;
  else if (s.state === "running")
    label = `Updating to ${s.target} (${s.phase ?? "starting"}) …`;
  else if (s.state === "failed") label = "Update failed";
  else label = `Update available: ${s.latest}`;

  return (
    <>
      <button
        type="button"
        className={`updatebanner ${s.state === "failed" ? "bad" : ""}`}
        onClick={() => setOpen(true)}
        title={s.available ? `${s.current} → ${s.latest}` : undefined}
      >
        {label}
      </button>
      {open && (
        <UpdateDialog
          status={s}
          restarting={restarting}
          onClose={() => setOpen(false)}
        />
      )}
    </>
  );
}

function UpdateDialog({
  status: s,
  restarting,
  onClose,
}: {
  status: UpdateStatus;
  restarting: string | null;
  onClose: () => void;
}) {
  const qc = useQueryClient();
  const start = useMutation({
    mutationFn: api.startUpdate,
    onSuccess: (st) => qc.setQueryData(["update"], st),
  });
  const inProgress = busy(s) || !!restarting;

  return (
    <Modal
      title={inProgress ? "Updating ADE" : `Update ADE to ${s.latest}`}
      onClose={onClose}
    >
      <p>
        <code>{s.current}</code> → <code>{s.target ?? s.latest}</code>
        {s.notes_url && (
          <>
            {" · "}
            <a href={s.notes_url} target="_blank" rel="noreferrer">
              Release notes
            </a>
          </>
        )}
      </p>
      {inProgress ? (
        <p className="muted">
          {restarting
            ? "The new version is installed. The daemon restarts; the dashboard reloads by itself."
            : `${s.phase ?? "starting"} …`}
        </p>
      ) : (
        <>
          <p>
            ADE downloads the release from GitHub, verifies its checksum,
            replaces the binary and restarts the daemon. The old version is kept
            (<code>ade update --rollback</code>).
          </p>
          {s.running_sessions + s.running_runs > 0 ? (
            <Notice tone="warn" title="Running agents are interrupted">
              {s.running_sessions} agent session(s) and {s.running_runs} run(s)
              are running. They become <em>interrupted</em> by the restart and
              can be resumed afterwards.
            </Notice>
          ) : (
            <p className="muted">No agents are running.</p>
          )}
          {s.state === "failed" && s.error && (
            <Notice tone="bad" title="The last update failed">
              {s.error}
            </Notice>
          )}
          {!s.may_update && (
            <Notice tone="info">
              Only the owner or an admin can update ADE.
            </Notice>
          )}
          {s.may_update && !s.can_update && s.reason && (
            <Notice tone="info">{s.reason}</Notice>
          )}
          {start.isError && (
            <Notice tone="bad">{errorMessage(start.error)}</Notice>
          )}
        </>
      )}
      {s.note && <p className="muted">Note: {s.note}</p>}
      <div className="actions">
        <button type="button" onClick={onClose}>
          {inProgress ? "Close" : "Cancel"}
        </button>
        {!inProgress && s.may_update && (
          <button
            type="button"
            className="primary"
            disabled={!s.can_update || start.isPending}
            onClick={() => start.mutate()}
          >
            {start.isPending ? "Starting …" : `Update to ${s.latest}`}
          </button>
        )}
      </div>
    </Modal>
  );
}
