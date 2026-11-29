import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useNavigate, useParams } from "react-router";
import { accounts, api, type Invitation, type User } from "../api";
import { CredentialsPanel } from "../components/credentials";
import { Badge, Notice } from "../components/ui";
import { errorMessage, formatTime, formatUSD } from "../format";
import { createPasskey, passkeysSupported, getPasskey } from "../passkey";

type PasskeyOptions = Parameters<typeof getPasskey>[0];
type CreationOptions = Parameters<typeof createPasskey>[0];

/** Reads and deletes the reason of a failed OIDC login (cookie ade_login_error). */
function takeLoginError(): string | null {
  const m = /(?:^|;\s*)ade_login_error=([^;]*)/.exec(document.cookie);
  if (!m) return null;
  document.cookie = "ade_login_error=; Max-Age=0; Path=/; Secure; SameSite=Lax";
  try {
    return decodeURIComponent((m[1] ?? "").replace(/\+/g, " ")) || null;
  } catch {
    return null;
  }
}

/** Login with a passkey (remote listener with user accounts). */
export function PasskeyLogin({ oidc, passkeys = true }: { oidc?: string; passkeys?: boolean }) {
  const qc = useQueryClient();
  // An OIDC login that failed comes back with the reason in a short-lived cookie.
  const [loginError] = useState(takeLoginError);
  const next = window.location.pathname + window.location.hash;
  const login = useMutation({
    mutationFn: async () => {
      const begin = await accounts.loginBegin();
      const answer = await getPasskey(begin.options as PasskeyOptions);
      return accounts.loginFinish(begin.ceremony, answer);
    },
    onSuccess: () => void qc.invalidateQueries(),
  });
  return (
    <div className="panel login">
      <h1>Sign in to ADE</h1>
      {loginError && <Notice tone="bad">{loginError}</Notice>}
      {oidc && (
        <a className="button primary" href={`/auth/oidc/login?next=${encodeURIComponent(next)}`}>
          Sign in with {oidc}
        </a>
      )}
      {passkeys &&
        (!passkeysSupported() ? (
          <Notice tone="bad">This browser doesn't support passkeys here (HTTPS needed).</Notice>
        ) : (
          <button type="button" className={oidc ? "" : "primary"} disabled={login.isPending} onClick={() => login.mutate()}>
            {login.isPending ? "Waiting for the passkey …" : "Sign in with passkey"}
          </button>
        ))}
      {login.isError && <Notice tone="bad">{errorMessage(login.error)}</Notice>}
      <p className="hint">{oidc ? `No account yet? Sign in with ${oidc}, or ask an admin.` : "No passkey yet? Ask an admin for an invitation link."}</p>
    </div>
  );
}

/** Registration of a passkey with an invitation link (/invite/:token). */
export function InvitePage() {
  const { token = "" } = useParams();
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [name, setName] = useState("");
  const inv = useQuery({ queryKey: ["invitation", token], queryFn: () => accounts.invitation(token), retry: false });
  const register = useMutation({
    mutationFn: async () => {
      const begin = await accounts.registerBegin(token);
      const answer = await createPasskey(begin.options as CreationOptions);
      return accounts.registerFinish(begin.ceremony, name, answer);
    },
    onSuccess: () => {
      void qc.invalidateQueries();
      void navigate("/");
    },
  });
  return (
    <div className="panel login">
      <h1>Create your passkey</h1>
      {inv.isPending && <p className="muted">Checking the invitation …</p>}
      {inv.isError && <Notice tone="bad">{errorMessage(inv.error)}</Notice>}
      {inv.data && (
        <>
          <p>
            Account <strong>{inv.data.display_name || inv.data.user}</strong>. The passkey is stored on this device (or your password manager) and
            replaces a password.
          </p>
          <label className="field">
            <span>Name of the passkey (optional)</span>
            <input value={name} onChange={(e) => setName(e.target.value)} placeholder="e.g. laptop" maxLength={100} />
          </label>
          <button type="button" className="primary" disabled={register.isPending || !passkeysSupported()} onClick={() => register.mutate()}>
            {register.isPending ? "Waiting for the passkey …" : "Create passkey"}
          </button>
          {!passkeysSupported() && <Notice tone="bad">This browser doesn't support passkeys here (HTTPS needed).</Notice>}
          {register.isError && <Notice tone="bad">{errorMessage(register.error)}</Notice>}
        </>
      )}
    </div>
  );
}

function InvitationLink({ inv }: { inv: Invitation }) {
  return (
    <Notice tone="info" title={`Invitation for ${inv.user.name}`}>
      Open on the user's device (once, within 7 days): <code className="wrap">{inv.url || `/invite/${inv.token}`}</code>
    </Notice>
  );
}

/** Own account: sessions and passkeys. */
export function AccountPage() {
  const qc = useQueryClient();
  const me = useQuery({ queryKey: ["me"], queryFn: accounts.me });
  const refresh = () => void qc.invalidateQueries({ queryKey: ["me"] });
  const end = useMutation({ mutationFn: (id?: string) => accounts.endSession(id), onSuccess: refresh });
  const remove = useMutation({ mutationFn: (id: string) => accounts.removePasskey(id), onSuccess: refresh });
  const invite = useMutation({ mutationFn: accounts.inviteMe });
  if (me.isPending) return <p className="muted">Loading …</p>;
  if (me.isError) return <Notice tone="bad">{errorMessage(me.error)}</Notice>;
  const m = me.data;
  if (!m.user) {
    return (
      <>
        <div className="pagehead">
          <h1>Account</h1>
        </div>
        <p className="hint pagehint">
          You are logged in as the owner of this machine (<code>ade start</code>), without a user account.
          {m.accounts
            ? " Accounts with passkeys are for the remote listener: create them with ade user add or on the Users page."
            : " Accounts need the remote listener (remote in config.yaml)."}
        </p>
      </>
    );
  }
  return (
    <>
      <div className="pagehead">
        <h1>
          {m.user.display_name || m.user.name} <Badge tone="neutral">{m.user.role}</Badge>
        </h1>
      </div>
      <MyCosts />
      <div className="sectionhead">
        <h2>Passkeys</h2>
        <button type="button" onClick={() => invite.mutate()} disabled={invite.isPending}>
          Add a passkey on another device
        </button>
      </div>
      {invite.data && <InvitationLink inv={invite.data} />}
      <div className="tablewrap">
        <table>
          <thead>
            <tr>
              <th>Name</th>
              <th>Created</th>
              <th>Last used</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {m.passkeys?.map((p) => (
              <tr key={p.id}>
                <td>{p.name || <span className="muted">unnamed</span>}</td>
                <td>{formatTime(p.created_at)}</td>
                <td>{p.last_used_at ? formatTime(p.last_used_at) : "–"}</td>
                <td>
                  <button type="button" className="link" disabled={(m.passkeys?.length ?? 0) <= 1} onClick={() => remove.mutate(p.id)}>
                    remove
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {remove.isError && <Notice tone="bad">{errorMessage(remove.error)}</Notice>}
      <Tokens />
      <CredentialsPanel
        owner={{ kind: "me" }}
        hint="Your own provider keys: your agents and runs use them (in the sandbox the egress proxy inserts them, the agent never sees them). Your GitHub or Azure DevOps token pushes, opens and merges the pull requests you and your runs deliver. Without one the project's applies."
      />
      <div className="sectionhead">
        <h2>Sessions</h2>
        <button type="button" onClick={() => end.mutate(undefined)}>
          Sign out everywhere
        </button>
      </div>
      <div className="tablewrap">
        <table>
          <thead>
            <tr>
              <th>Browser</th>
              <th>IP</th>
              <th>Last seen</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {m.sessions?.map((s) => (
              <tr key={s.id}>
                <td>
                  {s.user_agent || "–"} {s.id === m.current && <Badge tone="ok">this one</Badge>}
                </td>
                <td className="mono">{s.ip || "–"}</td>
                <td>{formatTime(s.last_seen_at)}</td>
                <td>
                  {s.id !== m.current && (
                    <button type="button" className="link" onClick={() => end.mutate(s.id)}>
                      sign out
                    </button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </>
  );
}

/** User administration (admins). */
export function UsersPage() {
  const qc = useQueryClient();
  const users = useQuery({ queryKey: ["users"], queryFn: accounts.users });
  const [name, setName] = useState("");
  const [role, setRole] = useState("member");
  const [email, setEmail] = useState("");
  const [inv, setInv] = useState<Invitation | null>(null);
  const refresh = () => void qc.invalidateQueries({ queryKey: ["users"] });
  const create = useMutation({
    mutationFn: () => accounts.createUser(name, role, undefined, email),
    onSuccess: (i) => {
      setInv(i);
      setName("");
      setEmail("");
      refresh();
    },
  });
  const usage = useQuery({ queryKey: ["usage", "users"], queryFn: () => api.usage() });
  const update = useMutation({
    mutationFn: ({ u, ...change }: { u: User; role?: string; disabled?: boolean; daily_budget_usd?: number; monthly_budget_usd?: number }) =>
      accounts.updateUser(u.id, change),
    onSuccess: refresh,
  });
  const invite = useMutation({ mutationFn: (u: User) => accounts.inviteUser(u.id), onSuccess: setInv });
  return (
    <>
      <div className="pagehead">
        <h1>Users</h1>
      </div>
      <p className="hint pagehint">
        Users sign in on the remote listener with passkeys. Admins manage users; members work in projects; viewers only read. Budgets limit the costs
        of all sessions a user starts, over all projects (UTC day and month, empty: none); when one is exceeded the session pauses until an admin
        raises it.
      </p>
      <form
        className="inline"
        onSubmit={(e) => {
          e.preventDefault();
          create.mutate();
        }}
      >
        <input value={name} onChange={(e) => setName(e.target.value)} placeholder="name, e.g. alice" required aria-label="Name" />
        <input
          type="email"
          value={email}
          onChange={(e) => setEmail(e.target.value)}
          placeholder="e-mail for single sign-on (optional)"
          aria-label="E-mail for single sign-on"
        />
        <select value={role} onChange={(e) => setRole(e.target.value)} aria-label="Role">
          <option value="member">member</option>
          <option value="viewer">viewer</option>
          <option value="admin">admin</option>
        </select>
        <button type="submit" className="primary" disabled={create.isPending || !name}>
          Create user
        </button>
      </form>
      {create.isError && <Notice tone="bad">{errorMessage(create.error)}</Notice>}
      {update.isError && <Notice tone="bad">{errorMessage(update.error)}</Notice>}
      {inv && <InvitationLink inv={inv} />}
      {users.isError && <Notice tone="bad">{errorMessage(users.error)}</Notice>}
      {users.data && (
        <div className="tablewrap">
          <table>
            <thead>
              <tr>
                <th>Name</th>
                <th>Role</th>
                <th>Status</th>
                <th>This month</th>
                <th>Budget/day</th>
                <th>Budget/month</th>
                <th>Created</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {users.data.map((u) => (
                <tr key={u.id}>
                  <td>
                    {u.name} {u.display_name && <span className="muted">{u.display_name}</span>}
                    {u.oidc_email && (
                      <div className="muted">
                        {u.oidc_email} {u.oidc_linked && <Badge tone="ok">SSO</Badge>}
                      </div>
                    )}
                  </td>
                  <td>
                    <select value={u.role} onChange={(e) => update.mutate({ u, role: e.target.value })} aria-label={`Role of ${u.name}`}>
                      <option value="member">member</option>
                      <option value="viewer">viewer</option>
                      <option value="admin">admin</option>
                    </select>
                  </td>
                  <td>{u.disabled_at ? <Badge tone="bad">disabled</Badge> : <Badge tone="ok">active</Badge>}</td>
                  <td>{usage.data?.users ? formatUSD(usage.data.users[u.name]?.cost_usd ?? 0) : "–"}</td>
                  <td>
                    <BudgetInput label={`Daily budget of ${u.name}`} value={u.daily_budget_usd} onSave={(v) => update.mutate({ u, daily_budget_usd: v })} />
                  </td>
                  <td>
                    <BudgetInput label={`Monthly budget of ${u.name}`} value={u.monthly_budget_usd} onSave={(v) => update.mutate({ u, monthly_budget_usd: v })} />
                  </td>
                  <td>{formatTime(u.created_at)}</td>
                  <td>
                    <button type="button" className="link" onClick={() => invite.mutate(u)}>
                      new link
                    </button>{" "}
                    <button type="button" className="link" onClick={() => update.mutate({ u, disabled: !u.disabled_at })}>
                      {u.disabled_at ? "enable" : "disable"}
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}

/** A budget in USD, saved when the field loses focus (empty or 0: none). */
function BudgetInput({ label, value, onSave }: { label: string; value?: number; onSave: (v: number) => void }) {
  const [text, setText] = useState(value ? String(value) : "");
  const save = () => {
    const v = text.trim() === "" ? 0 : Number(text);
    if (!Number.isFinite(v) || v < 0) {
      setText(value ? String(value) : "");
      return;
    }
    if (v !== (value ?? 0)) onSave(v);
  };
  return (
    <input
      type="number"
      min={0}
      step="any"
      className="budget"
      placeholder="none"
      aria-label={label}
      value={text}
      onChange={(e) => setText(e.target.value)}
      onBlur={save}
      onKeyDown={(e) => e.key === "Enter" && e.currentTarget.blur()}
    />
  );
}

/** The logged-in user's costs over all projects and their budgets (#142). */
function MyCosts() {
  const usage = useQuery({ queryKey: ["usage", "me"], queryFn: accounts.myUsage, refetchInterval: 30_000 });
  const projects = useQuery({ queryKey: ["projects"], queryFn: api.projects });
  if (usage.isError) return <Notice tone="bad">{errorMessage(usage.error)}</Notice>;
  if (!usage.data) return null;
  const u = usage.data;
  const names = new Map(projects.data?.map((p) => [p.id, p.name]));
  const line = (spent: number, budget?: number) => (budget ? `${formatUSD(spent)} of ${formatUSD(budget)}` : formatUSD(spent));
  const rows = Object.entries(u.projects).sort((a, b) => b[1].cost_usd - a[1].cost_usd);
  return (
    <>
      <div className="sectionhead first">
        <h2>Your costs</h2>
      </div>
      <p className="hint">
        Today: <strong>{line(u.day.cost_usd, u.daily_budget_usd)}</strong> · this month: <strong>{line(u.month.cost_usd, u.monthly_budget_usd)}</strong>
        {!u.daily_budget_usd && !u.monthly_budget_usd && " · no budget"}. Sessions you start count, in every project (UTC; prices as of{" "}
        {u.prices_as_of}).
      </p>
      {rows.length > 0 && (
        <div className="tablewrap">
          <table>
            <thead>
              <tr>
                <th>Project</th>
                <th>This month</th>
              </tr>
            </thead>
            <tbody>
              {rows.map(([id, t]) => (
                <tr key={id}>
                  <td>{names.get(id) ?? <span className="mono">{id}</span>}</td>
                  <td>
                    {formatUSD(t.cost_usd)}
                    {t.unpriced && <span className="muted"> + unpriced tokens</span>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}

/** Personal API tokens for the CLI and scripts (#143). */
function Tokens() {
  const qc = useQueryClient();
  const tokens = useQuery({ queryKey: ["tokens"], queryFn: accounts.tokens });
  const [name, setName] = useState("");
  const [scope, setScope] = useState("read");
  const [days, setDays] = useState(90);
  const [shown, setShown] = useState<string | null>(null);
  const refresh = () => void qc.invalidateQueries({ queryKey: ["tokens"] });
  const create = useMutation({
    mutationFn: () => accounts.createToken(name, scope, days),
    onSuccess: (r) => {
      setShown(r.token);
      setName("");
      refresh();
    },
  });
  const revoke = useMutation({ mutationFn: accounts.revokeToken, onSuccess: refresh });
  return (
    <>
      <div className="sectionhead">
        <h2>API tokens</h2>
      </div>
      <p className="hint">
        For scripts and the CLI on other machines (<code>ade login {window.location.origin}</code> creates one for you). Send as{" "}
        <code>Authorization: Bearer …</code>. Read tokens only read; write tokens have your permissions.
      </p>
      <form
        className="inline"
        onSubmit={(e) => {
          e.preventDefault();
          create.mutate();
        }}
      >
        <input value={name} onChange={(e) => setName(e.target.value)} placeholder="name, e.g. CI" required aria-label="Token name" />
        <select value={scope} onChange={(e) => setScope(e.target.value)} aria-label="Scope">
          <option value="read">read</option>
          <option value="write">write</option>
        </select>
        <select value={days} onChange={(e) => setDays(Number(e.target.value))} aria-label="Expiry">
          <option value={30}>30 days</option>
          <option value={90}>90 days</option>
          <option value={365}>1 year</option>
          <option value={0}>never</option>
        </select>
        <button type="submit" disabled={!name || create.isPending}>
          Create token
        </button>
      </form>
      {shown && (
        <Notice tone="info" title="Copy the token now – it is shown only once">
          <code className="wrap">{shown}</code>
        </Notice>
      )}
      {(create.isError || revoke.isError) && <Notice tone="bad">{errorMessage(create.error ?? revoke.error)}</Notice>}
      {tokens.data && tokens.data.length > 0 && (
        <div className="tablewrap">
          <table>
            <thead>
              <tr>
                <th>Name</th>
                <th>Scope</th>
                <th>Expires</th>
                <th>Last used</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {tokens.data.map((t) => (
                <tr key={t.id}>
                  <td>{t.name}</td>
                  <td>
                    <Badge tone={t.scope === "write" ? "warn" : "neutral"}>{t.scope}</Badge>
                  </td>
                  <td>{t.expires_at ? formatTime(t.expires_at) : "never"}</td>
                  <td>{t.last_used_at ? formatTime(t.last_used_at) : "–"}</td>
                  <td>
                    <button type="button" className="link" onClick={() => revoke.mutate(t.id)}>
                      revoke
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </>
  );
}

/** Confirmation of `ade login` (/cli-login?code=…). */
export function CLILoginPage() {
  const code = new URLSearchParams(window.location.search).get("code") ?? "";
  const info = useQuery({ queryKey: ["cli-login", code], queryFn: () => accounts.cliLogin(code), retry: false });
  const approve = useMutation({ mutationFn: () => accounts.approveCLILogin(code) });
  return (
    <div className="panel login">
      <h1>Sign in the CLI</h1>
      {info.isError && <Notice tone="bad">{errorMessage(info.error)}</Notice>}
      {info.data &&
        (approve.isSuccess ? (
          <Notice tone="info" title="Done">
            The CLI is signed in. You can close this page.
          </Notice>
        ) : (
          <>
            <p>
              <strong>{info.data.name || "ade login"}</strong> asks for access to ADE with your permissions. Only confirm if the code matches the one in your
              terminal:
            </p>
            <p className="mono" style={{ fontSize: "1.6rem" }}>
              {code}
            </p>
            <button type="button" className="primary" disabled={approve.isPending} onClick={() => approve.mutate()}>
              Confirm
            </button>
            {approve.isError && <Notice tone="bad">{errorMessage(approve.error)}</Notice>}
          </>
        ))}
    </div>
  );
}

