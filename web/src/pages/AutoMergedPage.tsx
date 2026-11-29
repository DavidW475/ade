import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router";
import { api, type AutoMergeEntry } from "../api";
import { Badge, Notice } from "../components/ui";
import { errorMessage, formatTime, shortCommit } from "../format";

const resultLabels: Record<
  AutoMergeEntry["result"],
  [string, "ok" | "warn" | "bad" | "busy" | "neutral"]
> = {
  merged: ["merged by ADE", "ok"],
  merged_elsewhere: ["merged", "ok"],
  waiting: ["waiting for checks", "busy"],
  stopped: ["stopped", "warn"],
  closed: ["closed", "neutral"],
};

/** Everything the auto_merge policies approved, with the outcome of each pull request (#138). */
export function AutoMergedPage() {
  const [days, setDays] = useState(7);
  const list = useQuery({
    queryKey: ["auto-merges", days],
    queryFn: () => api.autoMerges(days),
    refetchInterval: 30_000,
  });
  const state = useQuery({ queryKey: ["auto-merge"], queryFn: api.autoMerge });
  return (
    <>
      <div className="pagehead">
        <h1>Auto-merged</h1>
        <select
          value={days}
          onChange={(e) => setDays(Number(e.target.value))}
          aria-label="Period"
        >
          <option value={1}>last 24 hours</option>
          <option value={7}>last 7 days</option>
          <option value={30}>last 30 days</option>
          <option value={90}>last 90 days</option>
        </select>
      </div>
      <p className="hint pagehint">
        Gates that a project's <code>auto_merge</code> policy approved instead
        of a human, and what became of their pull requests.
        {state.data &&
          !state.data.allowed &&
          " Auto-merge is switched off in config.yaml."}
        {state.data?.allowed &&
          state.data.paused &&
          " Auto-merge is paused – resume it on a project page."}
      </p>
      {list.isPending && <p className="muted">Loading …</p>}
      {list.isError && <Notice tone="bad">{errorMessage(list.error)}</Notice>}
      {list.data && (
        <>
          <div className="gatefacts">
            <span>
              <strong>{list.data.summary.merged}</strong> merged
            </span>
            <span>
              <strong>{list.data.summary.stopped}</strong> stopped
            </span>
            <span>
              <strong>{list.data.summary.waiting}</strong> waiting
            </span>
            <span>
              <Badge tone={list.data.summary.reverted ? "bad" : "ok"}>
                {list.data.summary.reverted} reverted
              </Badge>
            </span>
            {list.data.summary.runs_done > 0 && (
              <span className="muted">
                {Math.round(
                  (100 * list.data.summary.merged) /
                    list.data.summary.runs_done,
                )}
                % of {list.data.summary.runs_done} finished runs with a pull
                request were merged automatically
              </span>
            )}
          </div>
          {list.data.entries.length === 0 ? (
            <div className="empty">
              <p>Nothing was merged automatically in this period.</p>
            </div>
          ) : (
            <div className="tablewrap">
              <table>
                <thead>
                  <tr>
                    <th>Decided</th>
                    <th>Run</th>
                    <th>Risk</th>
                    <th>Result</th>
                    <th>Pull request</th>
                  </tr>
                </thead>
                <tbody>
                  {list.data.entries.map((e) => {
                    const [label, tone] = resultLabels[e.result];
                    return (
                      <tr key={e.approval_id}>
                        <td>{formatTime(e.decided_at)}</td>
                        <td>
                          <Link to={`/runs/${e.run_id}`} className="mono">
                            {e.run_id}
                          </Link>{" "}
                          <span className="muted">{e.factory}</span>
                          {e.task && <div className="muted">{e.task}</div>}
                          <div className="muted" title={e.reason}>
                            {e.reason.replace(
                              /^approved by the auto_merge policy: /,
                              "",
                            )}
                          </div>
                        </td>
                        <td>
                          {e.risk ? (
                            <Badge tone={e.risk === "low" ? "ok" : "warn"}>
                              {e.risk}
                            </Badge>
                          ) : (
                            "–"
                          )}
                        </td>
                        <td>
                          <Badge tone={tone}>{label}</Badge>{" "}
                          {e.reverted && <Badge tone="bad">reverted</Badge>}
                          {e.message && e.result === "stopped" && (
                            <div className="muted">{e.message}</div>
                          )}
                        </td>
                        <td>
                          {e.pr_url ? (
                            <a href={e.pr_url} target="_blank" rel="noreferrer">
                              {e.pr_url.replace(/^https?:\/\//, "")}
                            </a>
                          ) : (
                            "–"
                          )}
                          {e.merge_commit && (
                            <div className="mono muted">
                              {shortCommit(e.merge_commit)}
                            </div>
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
      )}
    </>
  );
}
