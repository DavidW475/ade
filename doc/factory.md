# Software factories

A **factory** chains several independent agents with clear **roles** into a pipeline, e.g.
*plan → implement → review + test → human approves → merge*. Every role can have a **different
model** and **different permissions**.

## 1. Why independent agents?

- **Fresh context:** a reviewer who did not write the implementation overlooks less.
- **Different models:** different models make different mistakes; expensive models only where
  it pays off (planning, review), cheap ones for routine work (tests, formatting).
- **Least privilege:** planners and reviewers only need read access.

## 2. Definition (`.ade/factories/<name>.yaml`)

Factories live in the repository under `.ade/factories/<name>.yaml`, prompts relative to them
(not outside `.ade/factories/`). ADE reads them from the main repository, never from a
workspace. Without an own file the built-in template of the same name applies
(`examples/factories/`). Every field is listed in the
[configuration reference](configuration.md#factory-adefactoriesnameyaml).

Scope in **M9**: linear steps with `role`, `gate: human` and `action: pull_request` (as the last
step), at most one artifact per role (its last answer), inputs of type `text` (since M10 also
`branch`: the run's workspace starts from this branch, at most one per factory),
`budget.max_cost_usd` and `budget.max_duration`. Added in **M10**: structured artifacts with a
schema, conditions (`when`), loops (`goto`, `max_iterations`, `on_deny`) and parallel steps
(`parallel`), see [execution](#3-execution). Example:

```yaml
name: feature
description: Feature from issue/prompt to PR
inputs:
  task: { type: text, required: true }

roles:
  planner:
    adapter: claude
    model: opus            # alias, resolved through the provider configuration
    permissions: read
    prompt: prompts/planner.md
    outputs: [plan.md]

  implementer:
    adapter: claude
    model: sonnet
    permissions: write
    prompt: prompts/implementer.md
    inputs: [plan.md]

  reviewer:
    adapter: codex
    model: gpt-default
    permissions: read
    prompt: prompts/reviewer.md
    outputs:                 # { "verdict": "approve" | "changes", "comments": [...] }
      - { name: review.json, schema: schemas/review.json }

  tester:
    adapter: claude
    model: haiku
    permissions: write
    prompt: prompts/tester.md
    outputs: [test-report.json]

flow:
  - step: plan
    role: planner
  - step: approve-plan
    gate: human               # optional: approve the plan first
    show: [plan.md]           # the approval card shows the plan inline
  - step: implement
    role: implementer
  - parallel:
      - { step: review, role: reviewer }
      - { step: test,   role: tester }
  - step: decide
    when: "review.verdict == 'changes' || test.failed > 0"
    goto: implement           # loop with feedback
    max_iterations: 3
  - step: final
    gate: human
    show: [summary.md]
    on_deny: { goto: implement }   # denying with a reason = feedback
  - step: deliver
    action: pull_request

budget:
  max_cost_usd: 5.00
  max_duration: 2h
```

## 3. Execution

```mermaid
stateDiagram-v2
    [*] --> plan
    plan --> approve_plan
    approve_plan --> implement: approved
    approve_plan --> [*]: denied
    implement --> review_test
    state review_test {
        [*] --> review
        [*] --> test
    }
    review_test --> implement: changes needed (max. 3x)
    review_test --> final: ok
    final --> deliver: approved
    final --> implement: feedback
    deliver --> [*]
```

- A **run** is a state machine in SQLite (`runs`, `run_steps`); the definition is stored at
  start. After a restart the daemon continues: interrupted sessions via resume, open gates with a
  new approval.
- Every step with `role` starts a **normal agent session** – everything about dashboard, sandbox,
  IDE, approvals and costs applies unchanged. The step is done when the agent finishes its turn;
  if the session ends with an error or is stopped, the run fails.
- **Errors and limits:** if a role's last turn ends with an error of the CLI, that message is not
  the role's answer: no artifact is saved, no correction is requested, and the step fails with
  `role <name> failed: <message>`. Usage and rate limits (Claude subscription limit, API 429 /
  `rate_limit_error`, `overloaded_error`, Codex usage limit) are different: the run gets the
  status `limited` ("waiting for usage limit") and the step shows when it resumes. ADE resumes
  the same session one minute after the reset time if the message names one (e.g. `resets 5pm
  (UTC)`), otherwise with backoff (5, 10, 20, 40, then 60 minutes). After 8 waits of one step it
  fails with the limit message. The wait is stored in SQLite and survives a daemon restart; it
  does not count towards `max_duration`. Continuing the session by hand ends the wait.
- All roles of a run work in the **same workspace** (one branch). Sandbox or not is chosen at
  start for the whole run.
- **Read-only roles** (`permissions: read`) cannot change the workspace: in the sandbox they run
  in a second container with `/workspace` mounted read-only (same network, same egress proxy).
  Without a sandbox they work in a snapshot (clone of the workspace state with the base branch)
  that is deleted afterwards; Claude Code gets no `Edit`/`Write` there, Codex runs with
  `--sandbox read-only`. Only the sandbox offers real protection.
- **Artifacts:** a role's last answer becomes its artifact (`outputs`, e.g. `plan.md`). ADE stores
  it outside the workspace (`<data_dir>/runs/<run-id>/`), so it neither ends up in the branch nor
  can be changed by a later role, and passes it in the prompt to the roles that list it under
  `inputs`. All artifacts are shown in the dashboard and in the PR description.
- **Structured artifacts** (since M10): if an artifact ends in `.json`, the last answer must be
  JSON (the whole answer or the last ```` ```json ```` block). With
  `outputs: [{ name: review.json, schema: schemas/review.json }]` ADE also checks it against a
  schema (JSON or YAML, relative to the factory). A subset of JSON Schema is supported: `type`,
  `properties`, `required`, `enum`, `items`, `additionalProperties` (only `true`/`false`),
  `minimum`/`maximum`, `minLength`/`maxLength`, `minItems`/`maxItems`; ADE rejects other
  keywords when loading. The schema is part of the role's prompt. If the answer is invalid, the
  role gets the errors as a follow-up instruction and may correct twice; after that the step
  fails. The cleaned-up JSON is stored.
- **Gates** (`gate: human`) create an approval (kind `gate`, valid for 7 days); the run waits. A
  reason given when approving goes to the following roles as a note, "Deny" cancels the run. With
  `on_deny: { goto: implement }` the gate jumps back instead when denied; the reason is then
  required (the button is called "Back to implement") and is part of the next pass's prompt.
  With `show: [plan.md, …]` (artifacts of earlier steps, at most five, only on gates) the
  approval card shows these artifacts inline above the buttons, so the human does not have to
  open the run view. Markdown is rendered safely (no HTML, no images, links with their target
  and only `http(s)`/`mailto`), JSON is shown indented. Independent of `show`, the card starts
  with key facts: the review verdict (first structured artifact with a string field `verdict`),
  tests passed/failed (first one with numeric `passed` and `failed`), changed files and +/-
  lines, the pass `n of max` of the loop, the cost so far, the warning for sensitive paths and a
  link to the diff. A role's prompt also gets a section "Run history" with the reasons of
  earlier jumps back.
- **Pull request** (`action: pull_request`, last step): the daemon pushes the branch with the
  user's credentials and opens a PR. Workflows from a branch of the same repository run there
  with the repository's secrets, so a human must see the state beforehand (#103): before
  `pull_request` there must be a gate without `when`, after which no role with write permission
  runs (read-only roles and decisions are allowed; loops lead through the gate again). Otherwise
  ADE rejects the factory when loading. Whoever deliberately wants to deliver without a gate
  writes `unattended: true` on the action. Even then the run waits for an approval before the
  push if the diff changes `.github/workflows/`, `.github/actions/` or `.ade/`; denying cancels
  the run. Gates and the workspace's review view highlight such changes.
- **Conditions** (`when`): if false on a step with `role`, `gate` or `action`, the step is
  skipped. Paths start with the name of an earlier step and read fields from its structured
  artifact (`review.verdict`, `test.suite.failed`); missing fields are `null`. Allowed are strings
  (`'…'`), numbers, `true`/`false`/`null`, `== != < <= > >=`, `&& || !`, parentheses and
  `len(x)`. When loading, ADE checks that every path names an earlier step with a structured
  artifact and, if its schema lists fields, an existing field.
- **Parallel steps** (`parallel`): 2 to 8 role steps run at the same time; the group is done when
  all are done (or skipped by `when`). If one fails, ADE stops the others and the run fails.
  Because all work in the same workspace, at most one role of the group may have write
  permission; read-only roles run next to it in their reader container or snapshot. A group has
  no name and no condition of its own; a jump back to one of its members restarts the whole
  group. Members of a group do not see each other's artifacts (only the steps after it do). The
  remaining budget is split among the members at start; the time limit counts the time in which
  at least one role is working.
- **Loops:** a decision `{ step: decide, when: "…", goto: implement }` jumps back if the
  condition is true, otherwise it continues. A jump back creates a new pass for all steps from the
  target to the decision; earlier passes with their sessions and artifacts stay visible. In the
  new pass the roles get the latest artifacts (e.g. `review.json` with comments) and the reason
  for the jump. A role may also list an artifact as input that only a later step produces, if a
  jump from there leads back; in the first pass it is then missing. `max_iterations` (default 3,
  at most 20) limits the passes of a decision or of a gate with `on_deny`; when the limit is
  reached the run fails (decision with `on_exhausted: continue`: it continues without jumping;
  gate: the run is cancelled). The passes of the step are counted, regardless of which loop
  jumped back.
- **Budgets:** `max_cost_usd` applies to all sessions of the run together; every role starts with
  the remainder as session budget and pauses with a budget approval when it is exceeded (as in
  M8). `max_duration` limits the roles' working time (waiting at gates does not count); after
  that the run fails.
- **Checks** (`gate: checks`): the daemon runs the commands under `checks` in `project.yaml`
  (e.g. `make test`, `make lint`) one after another in the workspace – in the agent container for
  sandbox workspaces, with the same egress rules – each with its timeout. No LLM decides: exit
  code 0 is passed. The result `checks.json` (per check: command, exit code, duration, the end of
  the output) is shown on the run page and at later gates and can be an input of roles. If a check
  fails, `on_fail: { goto: implement }` jumps back (the implementer gets `checks.json` in its
  prompt); without `on_fail` the run fails. `max_iterations` and `on_exhausted` work as for
  decisions. `action: pull_request` refuses to run if the latest checks failed or the workspace
  changed after they passed, and the PR description gets a table of the checks. Checks cost no
  tokens; they count towards `max_duration`. A daemon restart during the checks runs them again.
  Without `checks` in `project.yaml` the step is skipped, so the templates work everywhere.
  `checks_required: true` makes the step mandatory for every factory with a pull request;
  triggered runs need it as soon as the project defines checks.
- **Auto-merge** (`auto_merge` in `project.yaml`, ADR-033): at the last human gate before
  `action: pull_request` ADE evaluates the project's policy. If every condition holds – risk at
  most `max_risk` (`low` or `medium`), no workflows or `.ade/` changed, a `gate: checks` passed for
  exactly these changes (`require.checks`, default on), the condition `require.review` (e.g.
  `review.verdict == 'approve'`) is true, the factory is listed in `factories` (empty: all), the
  gate wasn't denied by a human in an earlier pass, and auto-merge is neither switched off in
  `config.yaml` nor paused – the gate is approved by the policy (`decided_by: policy`, the gate
  card lists the reasons). The pull request is created as usual; the step then waits for the PR's
  checks at the provider (`require.ci`, default on; at most `ci_timeout`, default 1h) and merges it
  through the provider with `strategy` (branch protection applies, never as admin). Red checks,
  conflicts, a timeout or a pause stop auto-merge and leave the PR for a human. If a condition
  doesn't hold, the gate waits for a human as without a policy and shows what was missing.
- **Risk:** before every gate and whenever a condition reads `risk.level` or `risk.score`, the
  daemon assesses the workspace's changes deterministically (no LLM) and stores the result as
  the artifact `risk.json`; the gate card shows the level with its reasons. Rules: size (one point
  per 20 changed lines up to 60, plus one per file beyond three; files only in `risk.paths.low`
  don't count), dependency manifests and lock files (+15), migrations and `*.sql` (+20), deleted
  tests (+25), binary files (+10), paths in `risk.paths.high` (+25, at least `high`), and always
  `critical`: workflows/CI files, `.ade/`, `risk.paths.critical` and added lines that look like a
  secret. Score up to `thresholds.low` (20) is `low`, up to `thresholds.medium` (50) `medium`,
  above `high`. A structured artifact with a top-level field `risk` (`low` … `critical`, e.g.
  from an assessor role) can **raise** the level, never lower it. The step name `risk` and the
  artifact name `risk.json` are reserved. Example: `when: "risk.level != 'low'"` on a gate makes
  the human look only at riskier changes.

**Retry** (#131): a `failed` or `canceled` run whose workspace still exists can be continued
("Retry" on the run page, `ade run retry <run-id> [--from <step>]`, `POST /api/runs/{id}/retry`
with an optional `from_step`). The run keeps its ID, workspace, inputs, artifacts and costs. The
failed step gets a new pass with a new session (of a parallel group only the members that didn't
finish); with `from_step` every step from there to the failed one runs again, the earlier passes
stay as iterations. Done steps before stay done, approved gates stay approved. The costs so far
count towards `budget.max_cost_usd`: if it is used up, the retry needs `add_budget_usd` (the
dashboard offers the field). Each retry is recorded on the run (when, from which step, who).

## 4. Models and providers

Roles reference **aliases** (`opus`, `sonnet`, `gpt-default`) that the global configuration maps
to specific model IDs and providers. That way factory definitions in the repository stay stable
even when models change.

```yaml
# ~/.config/ade/config.yaml
models:
  opus:        { provider: anthropic, id: <current Opus ID> }
  sonnet:      { provider: anthropic, id: <current Sonnet ID> }
  haiku:       { provider: anthropic, id: <current Haiku ID> }
  gpt-default: { provider: openai,    id: <current model ID> }
```

Optionally a **LiteLLM** gateway can be configured as a provider to bundle many providers behind
one OpenAI-compatible interface.

## 5. Triggers

| Trigger | Milestone |
|---|---|
| Manually in the dashboard (enter a prompt) | M9 |
| API / CLI (`ade run feature --task "…" [--wait]`) | M9 |
| GitHub issue with a label (polling via `gh`) | M10 |
| Schedule (e.g. a nightly dependency update run) | M10 |

Automatic triggers are configured under `triggers` in `.ade/project.yaml` (from the main
repository):

```yaml
triggers:
  - name: features                 # unique within the project
    factory: feature
    inputs: { area: backend }      # fixed inputs (with issues, task comes from the issue)
    sandbox: true                  # default: true
    allow_unbudgeted: false        # default: the factory needs budget.max_cost_usd
    issues:                        # GitHub issues or Azure DevOps work items (alias: github_issues)
      label: "ade:feature"         # GitHub label / Azure DevOps tag
      authors: [octocat]           # optional: only issues of these users (Azure DevOps: e-mail)
      # states: [New, Active]      # Azure DevOps only (default: all except Closed/Done/Removed/Resolved)
      # types: [User Story, Bug]   # Azure DevOps only (default: all types)
      interval: 5m                 # polling interval (1m–24h)
      comment: true                # comment at start and end
  - name: nightly
    factory: deps
    inputs: { task: "Update dependencies" }
    schedule:
      cron: "0 3 * * 1-5"          # 5 fields or @daily, @hourly, …; system time zone
      catch_up: true               # catch up on a missed date after a pause (only the last one)
```

- **Issues:** the daemon polls the project's SCM provider at the interval (no webhook: ADE is not
  reachable from outside) – on GitHub `gh issue list --label …`, on Azure DevOps a WIQL query for
  work items of the project with the tag. Every open issue starts at most one run, also across
  restarts; title, URL and text become the task (`task`; HTML of work items as plain text, bugs
  without a description use the repro steps). ADE comments on the start and the end (link to the
  PR or error), the PR description starts with `Closes #<nr>` (GitHub) or `Fixes #<id>` and links
  the work item (Azure DevOps).
  ADE starts at most five runs per poll; a failed start (e.g. factory without a budget) is retried
  at the next poll and shown in the dashboard.
- **Schedule:** a new trigger counts from when it is first seen (nothing is caught up). If the
  daemon was off at the date, ADE only catches up on the last missed date (`catch_up: false`:
  none). If the previous run of the same trigger is still running, the date is skipped.
- **Security:** the text of an issue is untrusted input and can try to steer the agent (prompt
  injection). That is why triggered runs use the sandbox (with egress allowlist) and only run with
  a budget by default. On GitHub only users with at least triage permissions set labels; in public
  repositories still set `authors`, because anybody can open an issue that is labeled later – ADE
  checks who wrote the issue, not who set the label. Gates (`gate: human`) before the PR remain
  the most important brake; without a gate (`unattended: true`) only changes to workflows and
  `.ade/` stop the run.
- Triggers can be paused and resumed in the dashboard's project view (API:
  `POST /api/projects/{id}/triggers/{name}/pause`, `…/resume`);
  `GET /api/projects/{id}/triggers` returns the state, next poll or next date and the latest
  triggered runs. Runs carry their trigger (`trigger`, `trigger_ref`).
- A retried triggered run comments on its issue ("continues from step …") and reports its end
  again. **"Run again for issue #N"** on the run page
  (`POST /api/projects/{id}/triggers/{name}/issues/{nr}/run`) starts a new run in a new workspace
  with the trigger's settings, the old run's task and `Closes #N`, and replaces the old run for
  the issue – for when the old run is useless (e.g. a wrong plan). Removing and re-adding the
  label still doesn't start anything.

## 6. Templates

Factories that ship with ADE (in `examples/factories/`):

- **feature** – plan → approval → implementation → review (`review.json`) and test (`test.json`)
  in parallel → back to implementation as long as the reviewer wants changes or tests fail (at
  most three rounds, then the human decides) → assessment (`assessor`, read-only, writes the
  decision brief `assessment.md` with recommendation, requirements check, review, tests, risks
  and history) → approval with the assessment shown inline (denying with a reason leads back to the
  implementation) → PR
- **bugfix** – reproduce: write a test that must fail (`repro.json`; without a reproduction after
  two attempts the run fails) → fix → tests → back to the fix as long as tests fail → approval
  (shows `fix.md`) → PR
- **review-only** – two reviewers (different models) check the branch from the input `branch`
  independently and in parallel, an aggregator summarizes (`report.md`). Changes nothing, no PR.
  The workspace has no connection to the main repository: the reviewers see the state and the
  history of the branch, no diff against `main` – what to check (commits, directory) belongs in
  the task.
- **refactor** – plan in small steps → approval → exactly one step per pass (`progress.json`) with
  a test run afterwards, until the plan is done and everything is green (at most ten passes) →
  approval (shows `plan.md`) → PR

Prompts are under `examples/factories/prompts/`, schemas under `examples/factories/schemas/`. An
own factory with the same name in `.ade/factories/` replaces the template; its prompts and schemas
must then be there as well. The templates only use the adapter `claude` (models `opus`, `sonnet`,
`haiku`); for a second model from another provider, e.g. a reviewer can be switched to
`adapter: codex`.
