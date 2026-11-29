import { useQuery } from "@tanstack/react-query";
import { lazy, Suspense } from "react";
import { Link, Route, Routes } from "react-router";
import { accounts, fetchHealth, fetchSession } from "./api";
import { Notice } from "./components/ui";
import { errorMessage } from "./format";
import { ApprovalsNavBadge } from "./components/approvals";
import { UpdateBanner } from "./components/update";
import { AgentsPage } from "./pages/AgentsPage";
import { ApprovalsPage } from "./pages/ApprovalsPage";
import { AutoMergedPage } from "./pages/AutoMergedPage";
import { AccountPage, CLILoginPage, InvitePage, PasskeyLogin, UsersPage } from "./pages/AccountPages";
import { AuditPage } from "./pages/AuditPage";
import { NodesPage } from "./pages/NodesPage";
import { IdePage } from "./pages/IdePage";
import { ProjectPage } from "./pages/ProjectPage";
import { ProjectsPage } from "./pages/ProjectsPage";
import { RunPage } from "./pages/RunPage";
import { RunsPage } from "./pages/RunsPage";
import { WorkspacePage } from "./pages/WorkspacePage";

// The session page brings xterm.js – only load it when it is needed.
const SessionPage = lazy(() => import("./pages/SessionPage").then((m) => ({ default: m.SessionPage })));

export function App() {
  const health = useQuery({ queryKey: ["health"], queryFn: fetchHealth, refetchInterval: 15_000 });
  const session = useQuery({ queryKey: ["session"], queryFn: fetchSession });
  const auth = { ...session, data: session.data?.authenticated };
  const user = session.data?.user;
  const invite = typeof window !== "undefined" && window.location.pathname.startsWith("/invite/");

  return (
    <div className="app">
      <header className="topbar">
        <Link to="/" className="brand">
          <img src="/favicon.svg" alt="" width={24} height={24} />
          <span>ADE</span>
        </Link>
        <nav>
          <Link to="/">Projects</Link>
          <Link to="/agents">Agents</Link>
          <Link to="/runs">Runs</Link>
          <Link to="/auto-merged">Auto-merged</Link>
          {auth.data && session.data?.accounts && (!user || user.role === "admin") && <Link to="/users">Users</Link>}
          {auth.data && (!user || user.role === "admin") && <Link to="/audit">Audit</Link>}
          {auth.data && (!user || user.role === "admin") && <Link to="/nodes">Nodes</Link>}
          {auth.data && (
            <Link to="/approvals" className="navitem">
              Approvals <ApprovalsNavBadge />
            </Link>
          )}
        </nav>
        {auth.data && (
          <div className="whoami">
            <Link to="/account">{user ? user.display_name || user.name : "owner"}</Link>
            {user && (
              <button
                type="button"
                className="link"
                onClick={() => {
                  void accounts.logout().then(() => window.location.assign("/"));
                }}
              >
                sign out
              </button>
            )}
          </div>
        )}
        {auth.data && <UpdateBanner />}
        <div className="daemon" title={health.data ? `Schema ${health.data.schema}` : undefined}>
          {health.isError ? (
            <>
              <span className="dot bad" aria-hidden /> Daemon not reachable
            </>
          ) : health.data ? (
            <>
              <span className={`dot ${health.data.status === "ok" ? "ok" : "warn"}`} aria-hidden /> ADE is running ·{" "}
              {health.data.version}
            </>
          ) : (
            "…"
          )}
        </div>
      </header>

      <main className="content">
        {auth.isPending ? (
          <p className="muted">Connecting to the daemon …</p>
        ) : auth.isError ? (
          <Notice tone="bad" title="Daemon not reachable">
            {errorMessage(auth.error)}
          </Notice>
        ) : invite ? (
          <Routes>
            <Route path="/invite/:token" element={<InvitePage />} />
          </Routes>
        ) : !auth.data ? (
          session.data?.loginWithPasskey || session.data?.oidc ? (
            <PasskeyLogin oidc={session.data.oidc} passkeys={session.data.loginWithPasskey} />
          ) : (
            <Notice tone="info" title="Not logged in">
              To log in, run <code>ade start</code> in the terminal (on another machine: <code>ade start --remote</code>).
            </Notice>
          )
        ) : (
          <Routes>
            <Route path="/" element={<ProjectsPage />} />
            <Route path="/projects/:id" element={<ProjectPage />} />
            <Route path="/workspaces/:id" element={<WorkspacePage />} />
            <Route path="/agents" element={<AgentsPage />} />
            <Route path="/runs" element={<RunsPage />} />
            <Route path="/runs/:id" element={<RunPage />} />
            <Route path="/approvals" element={<ApprovalsPage />} />
            <Route path="/auto-merged" element={<AutoMergedPage />} />
            <Route path="/account" element={<AccountPage />} />
            <Route path="/users" element={<UsersPage />} />
            <Route path="/audit" element={<AuditPage />} />
            <Route path="/nodes" element={<NodesPage />} />
            <Route path="/cli-login" element={<CLILoginPage />} />
            <Route path="/ide/:id" element={<IdePage />} />
            <Route
              path="/sessions/:id"
              element={
                <Suspense fallback={<p className="muted">Loading …</p>}>
                  <SessionPage />
                </Suspense>
              }
            />
            <Route
              path="*"
              element={
                <Notice tone="warn" title="Page not found">
                  <Link to="/">To the project overview</Link>
                </Notice>
              }
            />
          </Routes>
        )}
      </main>
    </div>
  );
}
