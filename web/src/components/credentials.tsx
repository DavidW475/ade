import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { credentials, type CredentialOwner } from "../api";
import { errorMessage, formatTime } from "../format";
import { Notice } from "./ui";

const labels: Record<string, string> = {
  anthropic: "Anthropic (API key or claude setup-token)",
  openai: "OpenAI (API key)",
  github: "GitHub (token for push, pull requests, merges)",
  azure: "Azure DevOps (personal access token)",
};

/**
 * Credentials of the user or a project (M15, #142). Write-only: the daemon stores them
 * encrypted and only shows the last four characters.
 */
export function CredentialsPanel({ owner, hint }: { owner: CredentialOwner; hint: string }) {
  const qc = useQueryClient();
  const key = ["credentials", owner.kind, owner.kind === "project" ? owner.id : ""];
  const list = useQuery({ queryKey: key, queryFn: () => credentials.list(owner) });
  const [name, setName] = useState("anthropic");
  const [value, setValue] = useState("");
  const refresh = () => void qc.invalidateQueries({ queryKey: key });
  const set = useMutation({
    mutationFn: () => credentials.set(owner, name, value),
    onSuccess: () => {
      setValue("");
      refresh();
    },
  });
  const remove = useMutation({ mutationFn: (n: string) => credentials.remove(owner, n), onSuccess: refresh });
  const names = list.data?.names ?? Object.keys(labels);
  return (
    <>
      <div className="sectionhead">
        <h2>Credentials</h2>
      </div>
      <p className="hint">{hint}</p>
      {list.data && list.data.credentials.length > 0 && (
        <div className="tablewrap">
          <table>
            <thead>
              <tr>
                <th>Provider</th>
                <th>Value</th>
                <th>Updated</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {list.data.credentials.map((c) => (
                <tr key={c.name}>
                  <td>{labels[c.name] ?? c.name}</td>
                  <td className="mono">{c.hint}</td>
                  <td>
                    {formatTime(c.updated_at)}
                    {c.updated_by && <span className="muted"> by {c.updated_by}</span>}
                  </td>
                  <td>
                    <button type="button" className="link" onClick={() => remove.mutate(c.name)}>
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
          set.mutate();
        }}
      >
        <select value={name} onChange={(e) => setName(e.target.value)} aria-label="Provider">
          {names.map((n) => (
            <option key={n} value={n}>
              {labels[n] ?? n}
            </option>
          ))}
        </select>
        <input
          type="password"
          autoComplete="off"
          value={value}
          onChange={(e) => setValue(e.target.value)}
          placeholder="key or token"
          required
          aria-label="Value"
        />
        <button type="submit" disabled={!value || set.isPending}>
          {list.data?.credentials.some((c) => c.name === name) ? "Replace" : "Set"}
        </button>
      </form>
      {(set.isError || remove.isError || list.isError) && <Notice tone="bad">{errorMessage(set.error ?? remove.error ?? list.error)}</Notice>}
    </>
  );
}
