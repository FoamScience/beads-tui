# beads-tui design

A keyboard-first TUI for the global task DB (`BEADS_DIR=~/tasks/.beads`). Built around how the DB is actually used: agents write, the human supervises, triages and steers.

## Evidence

Sources: atuin shell history (58 `bd` commands), Claude transcripts under `~/.claude/projects` (~2,000 `bd` calls), the live DB (1,228 issues), and the beads skill / CLAUDE.md rules.

### Human (atuin)

| Pattern | Count | What it means |
|---|---|---|
| `bd list --status in_progress,pinned,deferred,... -w` | 27 | Main loop: a live view of active work. Tried `watch`, `-w`, even `vim` to keep it open. Status mix was edited about 12 times, so the filter set must be quick to change. |
| `bd show <id> [--long]` | 8 | Drill-down, usually from an id seen in the list. |
| `bd ready [--gated] [<epic>]` | 4 | What can start next, sometimes per epic. |
| `bd list --type epic / --level top / --parent <epic>` | 4 | Epic-level overview, then into one epic. |
| `for e in epics; bd swarm validate $e` | 2 | Epic graph health across all epics. |
| `bd list --status open --json \| jq 'no machine: label'` | 2 | Hygiene: open beads with no `machine:` label. |
| `bd update <id> --external-ref <wl-key>` | 2 | Linking root beads to wl worklog keys. |
| `bd dolt pull / push / sync` | 4 | Manual sync between machines. |

### Agents (transcripts)

`update` 543, `show` 312, `create` 188, `close` 173, `note` 126, `list --status` 119, `dep` 52, `search` 20, `label` 18, `comment` 18, `mol` 12. Agents produce a steady stream of status changes and notes; the human needs to see that stream, not repeat it.

### Data shape

- 240 open, 31 in progress, 62 blocked, 16 deferred, 941 closed; 35 epics; 1,194 of 1,228 have a parent.
- Labels: `machine:<host>` on ~790 issues (three hosts), `auto-ok` 32 (nightshift eligibility), `repo:*`, topic labels.
- `estimated_minutes` on 432, `external_ref` on 24 (wl keys, `commit:<sha>`), `metadata.refs` holds code locations (ratchet convention).
- `bd list --json --all` takes ~0.9 s and returns 3.3 MB.

## Assumptions

1. Single DB only (`~/tasks`); no per-repo `.beads`.
2. Read through `bd ... --json`, write through `bd` subcommands. No direct Dolt SQL. This keeps bd's validation and hooks in the write path.
3. Supervisor tool, not an agent replacement: creation is a quick form, bulk authoring stays with agents.
4. ratchet.nvim is not considered; the TUI stands on its own and opens `metadata.refs` in `$EDITOR`.
5. Current host is known (`hostname`), so "my machine" filters work without config.

## Mouse

The wheel acts on what is under the pointer. Over a text pane (the detail pane, split or full screen, and the Live ledger pane) it scrolls the text three lines per notch, pulling the cursor along only when it would leave the screen. Anywhere else it moves the selection to the next or previous bead, the same as `j`/`k` in that view (nodes in Graph). A left click on a tab in the header switches to it, leaving any open detail. Turning the mouse on means a plain drag no longer selects terminal text; most terminals still select with shift+drag. `ctrl+o` hands the mouse back to the terminal (plain drags select, the wheel does nothing in bt) and back again; the choice is remembered.

## Machine filter

One filter, chosen with `M` from any list tab and remembered, applies to Now, Backlog, Memories, Triage, Activity, Inbox, Milestones (the milestones and their member rows) and the molecules and wisps in Workflows: beads labelled for the selected machine (this one by default, or any `machine:` host, or all), plus beads with no machine label, which belong to nobody and so show everywhere. Graph keeps the whole dependency graph so no edge loses an end; search follows the filter too but `tab` inside it widens to every machine; formulas stay global (they are files), and so does `bt triage` unless given `--machine`; Goals filters only its list of next beads, so goal scores read the same on every machine.

## Information architecture

Five views, one shared detail pane. Number keys switch views.

| Key | View | Replaces |
|---|---|---|
| `1` | **Now**: in_progress, pinned, hooked, grouped by epic, live | `bd list --status ... -w` |
| `2` | **Activity**: a **Needs attention** section first, when herdr runs: open, unblocked beads nobody is moving, i.e. claimed only by ended sessions (`orphaned` when in progress, `abandoned +N` when N open beads sit under it), claimed by live sessions all idle or blocked 30+ min on a bead untouched as long (`stalled`), or next in an allowed lane queue whose lane has no session (`lane gap <lane>`); `R` resumes or focuses the session, or points a lane gap to bt dispatch; then **Collisions** and **Ready to merge** (sections below); then recent changes across the DB, newest first; an agent strip on top (up to 3 per line, fewer on narrow terminals) lists live Claude sessions, plus ended ones that still hold an unclosed bead or were touched in the last 3 days, with closed/assigned beads (every bead whose `claude_session.*` metadata names it, closed ones included), a bar, and for live sessions a state read from the transcript (`▶` working since the turn began, `⧗ bgN` waiting on N background commands or Slurm (tspn/tspg) jobs, `?` once their output has been silent 15 min, `⇉ spN` waiting on async subagents or its own busy bead sessions, `!` blocked, `◦` idle since the turn ended; background commands whose shell is gone count as done), else the age of its latest update; the machine bar adds `all idle Nm` or what is working and waited on; sessions whose name holds a bead id are not drawn, their beads count toward the session that claimed an ancestor bead, else a lane (or parent bead) cell; it hides when herdr is unavailable | scrolling agent output |
| `3` / `i` | **Inbox**: beads an agent labelled `human`, pending first; `r` responds (comment + close), `X` dismisses; a human bead that needs someone else's decision carries `waiting:<who>` next to `human` and drops out of the user's list into a group per who after it (an agenda for meetings with them), and `w` sets, replaces or clears it (empty hands the bead back); follows the same machine filter as Now and Backlog (`M`: this machine by default, all, or one host), and the header badge counts what that filter shows, except beads waiting on someone; a human bead with no machine label shows under every filter | `bd human list/respond/dismiss` |
| `4` | **Backlog**: unblocked work, filter by machine/label/epic | `bd ready` |
| `5` | **Memories**: the `bd remember` store, keys on the left and the selected memory wrapped on the right; `f` filters by key or content, `a` remembers, `A` remembers for this machine, `D` forgets, `y` copies the key | `bd memories`, `bd remember`, `bd forget` |
| `6` / `b` | **Milestones**: bd `milestone` beads, checkpoints that gather beads from several epics without moving them (e.g. what must close before the next optimization run). Members come in two kinds: targets of its blocking edges must close before the milestone can (`bd dep add <milestone> <bead>`; they keep it out of `bd ready`), targets of `tracks` edges (`bd dep add <milestone> <bead> -t tracks`) and its children are only followed. Open milestones first, soonest due first; each header shows active and blocked counts of the must-close members, a due chip (yellow inside 3 days, red overdue) and two bars: `gate` over the must-close members (green once all are closed) and `all` over every member. Below it a **must close** and a **tracking** section, each with its closed/total and its members under per-epic subheaders with that epic's closed/total; counts cover every member, milestones and member rows follow `M`. `H` adds closed milestones and closed members | `bd create -t milestone --due`, `bd dep add` |
| `7` | **Workflows**: formulas, protos, live molecules and wisps with their progress, current step, open gates and gate-resume candidates; `+` bonds a formula or molecule onto one | `bd formula`, `bd cook`, `bd mol pour/wisp/bond/squash/burn`, and `bd mol progress/current/last-activity/ready --gated` read from the snapshot |
| `8` | **Graph**: dependency DAG of an epic or issue, navigable; boxes wrap the full title and list each agent session recorded on the bead (`▶` working, `◦` idle, `○` ended), and every row is as tall as its tallest box so edges stay straight | `bd graph`, `bd dep`, `bd blocked` |
| `9` | **Triage**: hygiene violations (including open or in-progress non-epic beads no agent session has claimed), fixable inline | the jq one-liner, wl ref chores |
| `0` | **Live**: live ledgers (status `pinned`, label `live`, machine-filtered) rendered as ledgers: summary, the Current state table as an aligned grid, the Log newest first with date chips, and the design field as a plain-text Runbook; a ⚠ line names any departure from the ledger format in the beads skill. `+` appends a dated log line and `E` edits the description in `$EDITOR`, both written back with `bd update --body-file -` | `bd update --body-file -` |
| `@` | **Goals**: personal goal cycles (e.g. a 4-month goal agreement) read from `~/.config/bt/goals.toml` (`BT_GOALS` overrides), never stored in the beads DB. Each cycle has goals, each goal weighted items that point at beads and score as `points` (sum of accepted items) or a `ladder` (rungs locked until the previous one is accepted). An item is open, in progress, done (its bead closed, shown as a ghost bar) or accepted; only `x` accepts, written to `goals.accepted.toml` beside it so the hand-edited file is never rewritten. Panes: goals with earned and elapsed-time bars (`⚠ behind N` past 20 points), the selected goal's items, and the ready or in-progress beads under the selected item, which alone follow `M`. `h/l` pane, `c` next cycle, `n` creates a bead for an item without one, `E` edits goals.toml; past cycles are read-only. Now and Backlog tag beads under an item with its goal ids | `bd create` for missing items |
| `!` | **Jobs**: the Slurm jobs of this machine by lane, bead and dependency, with whole-card GPU load on top and the unresolved failures of the last 24 h above the lanes (section below); the tab label carries the running and waiting counts and turns red with `✗` on a failure the tab has not shown yet. Hidden on machines without `squeue`; the machine filter does not apply | `squeue`, `sacct`, `tspg` |
| `#` | **Topics**: progress on a topic the user types, across beads: steps done and left, live sessions and jobs (section below). The machine filter does not apply | reading beads, notes, sessions and the queue by hand |

`/` searches everywhere: rows whose id, title or labels contain the typed text come first, then issues ranked by BM25 over title, description and notes (any word order, the last word as a prefix while it is being typed). `Enter` opens detail. `g` on any row opens Graph rooted at its epic. `?` shows all keys.

## Screens

### 1 Now (default)

```
 beads  ~/tasks          Now  Ready  Epics  Triage  Activity      ● synced 2m  MS-7D15
 ──────────────────────────────────────────────────────────────────────────────────────
  status: in_progress pinned hooked   machine: any   (f to edit)          31 active

  tasks-8wk  Harvester: gather reputable sources                   ▰▰▰▱▱  3/5
  ▸ ◐ 8wk.20.1  P1  Literature adapters: OpenAlex, Crossref    ThinkPad  4h   45m
    ◐ 8wk.20.2  P1  Credibility gate: deterministic metadata   ThinkPad  4h   30m
    ◐ 8wk.10.1  P1  Fetch fallback: Unpaywall + S2             MS-7D15   1d    —

  tasks-e4u  Lean witness                                        ▰▰▰▰▱  233/251
    ◐ e4u.233   P1  bug  Witness conjunction reads proved      MS-7D15  12m  20m
    ◐ e4u.236   P1  bug  NaN particles drop out of reduction   MS-7D15   3m  20m

  (no epic)
    ◐ h1w.12    P0  First real CFD optimization study          MS-7D15   2d   2h
 ──────────────────────────────────────────────────────────────────────────────────────
  enter detail  s status  n note  c close  / search  f filter  r refresh  ? keys
```

- Columns: id (prefix trimmed), priority, type only when not `task`, title, machine, age since last update, estimate. Age turns amber past a threshold (stale agent).
- Claimed beads show their agent instead of the machine: bt polls `herdr pane list` every 3 s and matches each pane's live Claude session against the `claude_session.*` metadata the herdr-bd-sessions hook writes on `--claim` or `--status in_progress`. `▶ title` means working, `◦ title` idle, `○ gone` that the session has ended. The detail pane shows the same, and `R` jumps to that pane.
- In-progress rows also lead their title with the `/work` step the session recorded in the bead's `step` metadata (`claim`, `impl`, `gate`, `commit`), and the detail pane's meta line shows it as `step <value>`; a bead without one shows nothing.
- Rows changed since the last refresh flash once, then show a dim dot for a minute. This answers "what are the agents doing" without leaving the view.
- Filter chips are the status set the history shows being edited by hand; `f` toggles them, the choice persists.

### Detail pane (right split ≥140 cols, full screen below)

```
  ◐ tasks-e4u.233  bug  P1  in_progress            MS-7D15 · Claude · started 12m
  Lean witness conjunction: partially decided conjunction reads proved
  parent  tasks-e4u  Lean witness                 ext  LOCAL-27   est 20m
  labels  lean  machine:elwardi-MS-7D15

  Description ───────────────────────────────────────────────
  ...markdown rendered...
  Acceptance ────────────────────────────────────────────────
  Notes  (3) ────────────────────────────────────────────────
  12m  decision: chose X over Y because Z
  Deps   blocks 2  ·  blocked by 0  ·  discovered-from e4u.200
  Refs   src/witness.lean  WitnessReduce.reduce  :142        o open
```

The pane is a read-only pager with a vim cursor: `h j k l`, `w b e` and `W B E`, `0 ^ $`, `{ }`, `gg G` and counts (`5G`, `3w`), `H M L`, `ctrl+d/u/f/b`, `zz zt zb`, and `/` search with `n N`. The Live ledger pane takes the same keys once `tab` focuses it. Because `l`, `e` and `n` are motions here, the label, estimate and note actions move to `t`, `=` and `i` in the pane; `esc` goes back. Children, dependencies and dependents listed in the pane are links: `tab`/`shift+tab` move a cursor over them, `enter` opens one in the same pane, and `esc` walks back through the issues opened this way before closing the pane. Sections collapse with `Z`. Notes come newest first, since that is where agents leave their reasoning. Under the labels, a blocked issue shows its blocker chain (`waits on x.5 → x.3`), followed from its own blockers and then its ancestors' down to the first one that is free to move; list rows show the last link as `⊘ x.3`. A `time` line compares elapsed time (started to closed, wall clock) with the estimate, and parents roll this up over their closed descendants. An `Agent sessions` section lists the Claude sessions the herdr-bd-sessions hook recorded when an agent claimed the bead.

The `Jobs` section lists the bead's own Slurm jobs (not its children's) at any age: the live ones nested as in the tab, the last 5 finished, and one total line with job count, failures, core-hours and GPU-hours (run time holding a share or the card). Hours cover every run, failed, cancelled and requeued ones included; a requeued job counts once. Guessed links carry `~` and are counted. A bead without jobs has no section. Accounting is read once per bead, the first time it is shown, from the bead's creation on, one read at a time in the background; until it answers, the jobs the tab knows show with `reading accounting…`. A failed read is tried again after 30 s. While the shown bead has a live job, the queue and the finished jobs are read as often as with the tab open. When `squeue` fails, the section says so above the jobs, also for a bead with none known. Jobs finishing later are added from the tab's reads, and `r` reads the bead again. `enter` on a job opens it in the tab, which keeps listing it when it is older than 24 h.

### 5 Memories

The `bd remember` store, loaded with `bd memories --json` the first time the tab opens and again after each write or `r`. bd memories carry no labels, so a machine tag lives in the key: `@<host>:<rest>` belongs to that host, any other key to every machine. The shared `M` filter applies as on the bead tabs (the selected machine's memories plus untagged ones). `A` stores one under `@<this host>:` with a key built like bd's own (first eight words of the content). The list shows only the slug; the scope (`global` or the repo) and the machine are drawn as labels, on the row and above the content. `bd prime` still injects every memory on every machine. The detail pane stays closed since a memory is not a bead.

### 9 Triage

Above the checklist, a hygiene summary of the beads the machine filter selects, as icon chips that wrap to the width: total beads, share closed, and how many are open, in progress, blocked (by status or by an open dependency, as the glyphs show it), deferred or pinned; then the problems among the not-closed ones, green at zero and yellow otherwise: stale (no update for 30 days, with its share; deferred and pinned beads are left alone on purpose and never count, matching `bd stale`), idle (14 days), no estimate, in progress with no assignee, no description, and the P0/P1 load with its share. The header takes at most a third of the height; on short terminals the status breakdown goes first, then the problem chips.

A checklist of rule violations, each row fixable in place:

| Rule | Fix key |
|---|---|
| open/in_progress without `machine:` label | `m` add this host or pick |
| root bead without `external_ref` (wl key) | `x` pick from `wl list --json` |
| root bead without `estimated_minutes` | `e` |
| task with no parent epic | report only |
| in_progress with no update for 3 days | `s` change status |
| open epic whose children are all closed (same set as `bd epic close-eligible`) | `c` close |
| code-touching task without `metadata.refs` | report only |
| text says duplicate of / absorbed by / superseded by / folded into `<id>` of a known bead (open or closed), with no dependency (any type, either way, parent-child included) between the two; negated or conditional phrases, fenced code, quote lines, quoted text and sentences about a third bead are skipped | `F` confirm `bd dep add <bead> <id> --type duplicates` (duplicate of) or `--type supersedes` (the rest), every claim of every marked bead; links only, closes nothing |
| open/in_progress bead whose parent is closed | `P` pick an open epic (not the bead or its descendants), or close |
| open/in_progress bead whose parent is missing from the database | `P` as above |

The checklist opens with three aging sections, ahead of the rules above, one each for P1, P2 and P3 (`s` change status): open, non-epic beads created before local midnight N days ago (`updated_at` is ignored). N is 14 by default; `A` changes it and the value is kept in `state.json` as `aging_days`. Unlike the other rules, these sections need an exact `machine:` label for the machine the `M` filter selects, so unlabelled beads never show. Under `all` they need any `machine:` label.

Rules come from the CLAUDE.md beads rules, so the TUI enforces the same contract agents are told to follow.

`bt triage --json` prints the same rules without opening the TUI, for handing to a cleanup agent: per rule an id, a count and the offending issues (id, title, status, type, priority, parent, epic, labels, external ref, estimate, updated time) plus a ready-to-edit `bd` fix command. Placeholders such as `<host>` stay unresolved, and `known_machines` lists the existing `machine:` labels so the agent picks the right one instead of defaulting to the current box. `--machine` narrows it the way the TUI filter does (this host, a named host, or `all`) and the JSON echoes the choice as `machine`. The aging sections come first as rules `aging-p1` to `aging-p3`, and `--aging-days <n>` sets their N (default 14). `bt triage` without `--json` prints a plain list.

`bt goals --json` prints the current goal cycle (dates, elapsed and earned %, warnings such as points not summing to 100) and per goal its score, unaccepted-done share, behind flag and items with bead, title, state and acceptance date; without `--json` it prints the same as text.

## Actions

| Key | Action | bd call |
|---|---|---|
| `s` | status picker | `bd update <id> --status` |
| `c` | close with reason | `bd close <id> --reason` |
| `n` | add note | `bd note <id>` |
| `l` / `m` | label edit / machine label | `bd label add/remove` |
| `x` | external ref (wl picker) | `bd update --external-ref` |
| `e` | estimate | `bd update -e` |
| `d` | defer until | `bd update --defer` |
| `a` | quick create child of current epic | `bd create --parent -t` |
| `o` | open ref in `$EDITOR` | none |
| `y` | yank id(s) | none |
| `R` | resume the agent: focus its herdr pane if still open, else `claude --resume <session>` in the session's directory | `herdr workspace/tab/agent focus` |
| `space` / `esc` | mark rows / clear marks; `s c p l m x e d C y` then act on every marked issue in one bd call | `bd update <ids…>`, `bd close <ids…>` |
| `S` | sync with the Dolt remote | `bd sync` |

Writes are optimistic: the row updates at once, and a failed command reverts it and shows the stderr line in the footer. Close and status changes on epics ask for confirmation.

## Collisions

Activity lists, after **Needs attention**, a **Collisions** section: pairs of in-progress beads that touch the same files in one repo, one line per pair with the repo, the shared files and a tier, its two beads under it. Each bead's files are the files its branch changed since it left the repo's target (`git diff target...tip`, the branch's own work, not what the target gained since) plus what a worktree that has the branch checked out holds modified or untracked, and the `file` of each of its code refs (`metadata.refs`, relative to the ref's `repo`, else the bead's; an absolute path is made relative to the ref's repo dir, the bead's worktree or the main checkout, through symlinks, and dropped when under none; a directory touches every file under it). A branch in a gitbutler stack is diffed against the branch beneath it, so a stacked branch carries only its own commits. Beads on one branch never pair with each other: they share its diff. The tier is the pair's best over its shared files:

- **observed**: both beads have the file in their diff, so both are changing it now;
- **corroborated**: one has it in its diff, the other names it in its refs;
- **explicit**: both only name it in their refs, which says where work will go, not that it has.

A file that 4 or more branches touch (a bead on no branch counting as its own) is a hub (a registry, a `go.mod`, a shared view): it shows as one line with its bead count instead of every pair, since 4 beads already make 6 pairs that say the same thing. A bead whose files cannot be read (no repo holds its branch, the branch has no tip, a git call failed) shows the error in a `not checked` line and touches nothing. The section header says when the files were read (`files as of HH:MM:SS`, when the last scan finished; `rescanning` while one runs).

It reuses the Ready to merge scan (below): the same bead to repo resolution, branch tips and target, the same background cadence and the same 20 s deadline per call, and it only reads (`git diff --name-only` per branch, cached per (tip, target); `git diff --name-only HEAD` and `ls-files --others` per checked-out worktree, every scan). The main checkout of a gitbutler repo sits on `gitbutler/workspace`, which no bead names, so its uncommitted changes, shared by every lane, count for nobody until committed to a branch. The machine filter applies to both beads of a pair, and a bead that left in-progress since the scan drops out at once.

## Ready to merge

Activity lists, after **Collisions**, a **Ready to merge** section: branches named by closed beads (`branch=<but branch>` metadata, kept after merge) whose work is not yet on their repo's target, one line per branch with the repo, the branch and its but cliId as of the last scan (what `bmerge` takes; `not applied` when but does not hold it), its closed beads under it. The section header says when the oldest shown id was read (`ids as of HH:MM:SS`, the moment but was asked in that repo; `rescanning` while a scan runs); an id is only as current as that time, so after a merge wait for the rescan before the next `bmerge`. A branch is left out while any bead naming it is not closed, whatever repo that bead mapped to (its branch may not exist there yet) or none, or if it appeared since the scan. It lives in Activity rather than its own tab or the Inbox: Needs attention already lists work nobody is moving, which finished work sitting on an unmerged branch is.

- **Repo of a bead.** The DB spans every repo, so a bead's candidates are, in order: its `worktree` metadata, its first code ref's `repo`, the `cwd` of its `claude_session.*` transcripts (`~/.claude/projects/*/<uuid>.jsonl`), its `repo:<name>` label (`~/repo/<name>`), its lane (`lane` metadata or `lane:` label: the lane's lanes.toml `cwd`, else `~/repo/<lane>`). It maps to the main checkout of the first candidate that holds its branch, else of the first that is a repo. Each dir goes through `git rev-parse --git-common-dir`, so gitbutler worktrees land on their repo. Transcripts only exist on the machine that ran the session, which is the one the machine filter shows by default.
- **Merged or not.** The target is gitbutler's where gitbutler manages the repo (the upstream tip `but status --json` reports, else its merge base; what `bmerge` merges into), else `origin/HEAD`, else `origin/main`. The tip is the local branch (or the gitbutler worktree of that name), else `origin/<branch>`; a branch with neither is left out, since nothing says what it held. `bmerge` rebase-merges, so a tip counts as merged when it is an ancestor of the target or `git cherry` finds all its patches there. `external_ref commit:<sha>` is not used: review fixes amend after it is linked, so it goes stale. Nothing is fetched: the target is as of the last `but pull` or fetch. Failures show instead of a guess: a repo whose `but status`, target or refs cannot be read gets a `not checked: <error>` line, and a branch whose `git merge-base`, `git cherry` or `but worktree list` fails shows the error in place of its id.
- **Cost.** A scan runs in the background at most once a minute; entering Activity or `r` asks for one, which stays pending until it starts: after the running scan and once no load is in flight, so after `r` it sees the reloaded beads. It is never on the render path, and only reads (`git rev-parse`, `for-each-ref`, `worktree list`, `merge-base`, `cherry`; `but status --json` and, for an unmerged branch with no applied id, `but worktree list --json`, only in repos with `.git/gitbutler`). Every call has a 20 s deadline. Repo roots (hits only), transcript cwds and merge verdicts per (tip, target) are cached, failures never; cliIds are read again every scan, since a stale one makes `bmerge` silently do nothing. On 5600 issues and a dozen repos the first scan takes about 5 s, later ones about 1.5 s.
- The machine filter applies to the beads listed, as on the other tabs.

## Data and refresh

- Reads go over SQL to the dolt sql-server bd runs on (bd server mode), resolved like bd from `BEADS_DIR`: `metadata.json`, then the port from `BEADS_DOLT_SERVER_PORT`, `dolt-server.port` or `config.yaml` `dolt.port`. bt does not read an embedded-mode DB. Writes, formulas and molecules still run bd subcommands: bd's write path (content hashes, row ids, events, `is_blocked`, the Dolt commit) stays bd's.
- One full snapshot, bd's own list query (`bd list --all --limit 0 --include-ephemeral --include-gates`, issues and wisps tables), held in memory; views are filters over it, except for wisps and gates, which only the Workflows tab lists (see 7 Workflows). A full read takes about 0.2 s on 5600 issues.
- The last snapshot is cached in `~/.cache/bt/`, so bt draws in about 0.25 s and refreshes in the background.
- Change detection polls `DOLT_HASHOF_DB()` (the working set hash, which every write moves) once a second, at most every 10 s after a load. A reload reads only the issues whose rows changed in `DOLT_DIFF` between the last read HEAD and the working set (issues, labels, edges both ways, comments, and their wisp tables), and drops the ones no longer listed, so deletions show without a full read. A HEAD that cannot be diffed falls back to a full read; a failed load retries after 5 s.
- Loads carry a generation number, and a snapshot that arrives while a write is in flight is dropped, so optimistic edits never flicker back.
- Comments load over SQL when the detail opens, and reload when the comment count changes.
- `S` runs `bd sync`; the header shows the time since the last sync.

## Jobs

`internal/slurm` reads the queue, links and arranges the jobs, and changes one only to cancel it; `jobStore` in `internal/ui/jobs.go` holds the result for every view, and the tab only draws it. Queue, accounting and GPU are read by separate commands, so a slow one holds back no other; a failing one shows in the header with the time of its last answer.

- **Link:** tspn writes `~/.local/state/tsp-jobs/<job id>.bead` (`program=`, `session=`, `bead=`, `source=`) and the full command in `<job id>.cmd`. Both are read with the queue and accounting in the background. A file naming only the session groups its jobs under `session <name>, bead unclear`. A missing or empty file, or one older than the job's submit time (job ids can restart, so it belongs to an earlier job; not checked on requeued jobs, whose submit time is reset), means no link: bt then guesses from bead ids the DB knows: a `--bead` or `TSP_BEAD=` argument in the command (the recorded one, else the job name), else the deepest one in the working directory, else the first id in the command. When two records share a job id, the one submitted last counts. Guesses are marked `~` on the job and `guessed` on a bead whose every job is one. The rest are `unlinked`, per lane.
- **Tree:** lane (Slurm account), bead, job; lanes and beads with live jobs come first. A waiting job nests under the newest job of its own group it waits on; every other prerequisite (another bead or lane, or already finished) shows as `waits for <id> (<name>)`. `w` jumps to the job waited on, asking which when there are several. Running jobs come first, then pending ones by priority. A held job reads `held` and one whose dependency can no longer be met `never runs`; neither shows a queue time. Finished jobs fold into one `N done, M failed` line per bead, which `enter` unfolds.
- **Failed strip:** failures (failed, timeout, out of memory, node or boot failure, deadline) of the last 24 h after which the same program has not succeeded for the same bead, or in the same lane for a job without one. The program is the one tspn recorded, so a retry with other arguments clears a failure. For jobs without one bt derives it from the command (`make <target>`, a `.gd` scene, the script behind `bash` or `uv run`, else the command's base name), looking through `trec run … --`. Checks run to fail (a `--label` starting with `fail-first` in the command, or `fail-first` or `failfirst` in a word of the job name that is not a path) never show here: the tree lists them dimmed as `expected`, and the folded line counts them apart from the failures. One row per program and bead with `×N`, newest first, the 5 newest until `+N more` is unfolded. `enter` finds the job in the tree. The tab's badge follows the same rule.
- **Times:** a pending job shows its queue time since it could first have started, one waiting on another job shows none, all others their run time. Slurm's expected start is never shown. A job that left the queue reads `ended` until accounting names its result.
- **Usage:** `internal/slurm/usage.go` reads a running job's CPU time, waiting time and memory from its cgroup (`/sys/fs/cgroup/system.slice/<node>_slurmstepd.scope/job_<id>/`, a path built from the squeue listing, never searched for) and a finished job's from the `.cpu`, `.psi` and `.mem` files tspn leaves. All running jobs are read in the command that runs squeue, the finished ones in the one that runs sacct. Files older than the run's start belong to an earlier run and are skipped. A missing or empty file means not recorded, never 0. The output and `.gpu` file of the selected job are read at most once a second.
- **Allocation marks:** a job row shows average busy over requested cores, such as `1.4/6c`, with `↓` when it asked for too many and `↑` for too few; the pane and the output pager name the better request, and a lane shows the cores its running jobs keep busy now (their average until a second reading) over the cores they hold, or only the latter while one of them is not measured. Too many: at least 1.5x the average kept busy, and the suggested request, the average plus 25% rounded up as tspn sizes one, frees a whole core. Too few: some task waited for a core more than 50% of the run time (a first guess to tune), which wins over too many. Nothing is judged before 60 s of running, and without waiting time there is no `↑`, which the pane says. GPU load gets no verdict.
- **Short terminals:** the pane drops a long command's lines beyond the third first, then its graphs, then wrapped lines and lesser facts, so some output always shows.
- **Names:** rows show the job name, which tspn keeps short; the pane adds the recorded command, wrapped to at most 10 lines. A job without a recorded command has it as its name, and the pane shows that in 3 lines.
- **Pane:** from 140 columns the selected job shows beside the list: facts, CPU and memory, the GPU % and VRAM graphs from its `.gpu` file (the whole run, each cell the mean of its stretch; VRAM scaled to the job's own peak) and the end of its output. `enter` opens the output in the pager at any width. The pager follows the output while its cursor is on the last line and holds the text still otherwise. Only the last 32 KiB (pane) or 512 KiB (pager) are read, escape sequences and control characters are dropped, and a progress line rewritten with carriage returns keeps its last state.
- **Actions:** on a job, `B` opens its bead's detail (`esc` returns), `R` goes to its agent and `X` cancels it. There is no bulk cancel, hold or requeue. `R` asks herdr first and focuses the session that queued the job, else a live agent of the bead. Only when herdr shows neither does it resume the session with `claude --resume`; when herdr does not answer it does nothing but say so.
- **Cancel:** the dialog names the job, its bead and session, and every job waiting on it, directly or through others: those that need its success (`afterok`), which Slurm drops with it (`DependencyParameters=kill_invalid_depend`), those that then `will start` (`afterany`, `afternotok`, `after`) and those that keep waiting for others. A list longer than the box scrolls, and yes is not taken before all of it was shown. On yes, `internal/slurm/cancel.go` reads the queue again and cancels nothing when the job has ended, has another submit time (requeued, or the id was reused) or would now take a job the dialog did not list. It then runs `scancel <id>` for that one job and, whatever scancel answered, reads the state of the job and of the dependents it should drop, waiting up to 2 s for those. The footer reports these states: `cancelled` only when Slurm says so, `not confirmed` or `unknown` otherwise. Anything but a full success stays there until a key is pressed.
- **Colours:** running blue, pending grey, waiting on a job dim grey, completed green, failed red, cancelled yellow, requeued magenta, always next to an icon and the state word.
- **Refresh:** while the tab is open, one `squeue --json` every 3 s (with one `nvidia-smi`) and one `sacct` every 30 s; otherwise both every 3 min. Activity's session states use the same squeue listing, so it stays at 3 s while a live session waits on a job it queued.

## Topics

`/` lists the topics there are and takes a new one, with a repo in front when the first word is a known one. `internal/topic` holds the topic, its prompts and its file; `internal/ui/topics.go` draws it.

- **Beads:** the repo (a label, the description, or a title up to the root) and the type (no epics) narrow the beads. The BM25 index of `/` ranks them on the topic's words and gives the best 25; `internal/embed` adds up to 10 that those lack but that are close in meaning, with the model2vec model `minishlab/potion-retrieval-32M` from the Hugging Face cache. The rankings are not fused: measured on this DB, fusion finds fewer linked beads than BM25 alone. Without the model the header says `matched by words only`; bt never downloads it. From these, Haiku picks those that belong, 12 at most. Near misses show as maybe related and are not counted. `r` only adds beads, since two picks can differ; `+` adds and `-` drops by hand, and a dropped bead is not picked again.
- **Steps:** Haiku reads each open bead in a call of its own, 4 at a time, from its text, notes and job list. It also maps every acceptance criterion to a step; one without a step is listed as left to do. A bead that cannot be read keeps its old steps and is named under Watch. While it works, a spinner moves in the header, with the count of beads read, and on each bead still to come; every bead shows its steps as soon as they arrive. Closing a bead completes its steps without a call.
- **Calls:** only for a new topic, `r`, another repo and `+`. `claude -p` runs without tools, so bead text cannot make it act. Sessions, jobs, blockers and bead states come from what bt polls anyway; `N changed since` counts beads edited after the last read.
- **Lane topics:** text that names a lane next to the word lane (`what bugs lane is up to now`) takes the lane's beads instead of matching: in progress with the lane recorded in the bead's `lane` metadata, a `lane:` label or the lane as assignee, plus beads added by hand. No pick call; each is read as above. NOW shows them with sessions and jobs. LARGER WORK groups them under their parents with the parent's closed/total children; a parent of up to 20 children lists its open ones and folds what closed earlier into a count, a larger one (a release epic) lists only the lane's work in it. Each group also lists what the lane closed there in the last 3 days, 5 at most: one day is empty for most lanes, a week runs to 60-80 beads for the busy ones (December 2026). The bead list follows the DB live; a bead that starts later shows `not read` until `r`.
- **Progress:** steps count equally, so the bar is not a share of time.
- **Storage:** `s` keeps a topic with its beads and steps in `~/.config/bt/topics.json`; others go when bt quits. The tab itself writes nothing to the beads DB.

## Orchestrate lanes

Activity's **Needs attention** also lists what an orchestrate run on this machine would miss receipts of, read from its lane state (`$ORCH_STATE`, default `~/.cache/orch/lanes/<lane>/`): in-progress beads a lane's `sessions` file lists while no `watch.sh` has held the lane's `lock` for `WATCH_GRACE_MIN` minutes (default 20; `no watcher <lane>`), and in-progress beads whose `lane` metadata names a lane whose `sessions` file does not list them (`unlisted <lane>`). A `lane` with no state dir is a plain label, never flagged. The holder is a FLOCK on the lock file's device and inode in `/proc/locks`, read without taking the lock: `watch.sh` refuses to start while anything holds it. The grace covers the gap between watchers: `watch.sh` exits on every event and is armed again later, and each arm truncates the lock, which dates its mtime. Without `/proc/locks` every lane counts as watched.

## Stack

Go + Bubble Tea + Lip Gloss + Bubbles + Glamour (markdown). Same language as bd, single binary, Glamour renders descriptions the way `bd show` already does.

### 8 Graph

Layered DAG computed from the in-memory snapshot with the same layering as `bd graph` (longest path over blocking edges), so it updates live without another bd call. Layer 0 sits on the left; nodes in one column can run in parallel. Long edges pass through placeholder slots in the layers they skip, and a barycenter pass orders each column to keep lines straight. Nodes are compact boxes (status glyph, short title, id, priority, estimate) colored by status. Prerequisites outside the epic appear as dashed boxes. Only blocking edges are drawn; `related`, `discovered-from` and the rest are listed in the detail pane.

```
  tasks-gpj  beads-tui
   layer 0             layer 1           layer 2           layer 3
  ┌──────────┐        ┌──────────┐      ┌──────────┐      ┌──────────┐
  │○ gpj.1   │──┬────▶│○ gpj.3   │─────▶│○ gpj.4   │─────▶│○ gpj.7   │
  │ Scaffold │  │     │ Detail   │      │ Actions  │      │ Triage   │
  └──────────┘  │     └──────────┘      └──────────┘      └──────────┘
                ├────▶ gpj.2 Now   gpj.5 Ready   gpj.6 Epics ...
```

- `h/j/k/l` moves between nodes along edges; `Enter` opens detail; the selected node's upstream and downstream paths are highlighted.
- Edit edges in place: `D` add a dependency (pick target, pick type), `X` remove the selected edge. Each edit runs `bd dep add/remove`, then `bd swarm validate`, and shows a new cycle or reversed edge in the footer before it hits the rest of the graph.
- Wide graphs scroll horizontally; layers wider than the screen collapse to `+N more`, which expands on `Enter`.

### 7 Workflows

One tab for everything workflow-related, opening with the machine card like the other tabs. Three panes: formulas (from all `bd formula list` search paths), live molecules and wisps, and a preview. Molecules and wisps come from the snapshot, which reads `bd list --all --include-ephemeral` so wisps arrive with the rest; separate `bd mol wisp list` / `bd mol stale` reads ran into the read timeout while Dolt was locked. The snapshot keeps the ephemeral rows apart, so wisps show only here: no other tab, triage rule, hygiene count or `bt dispatch` lists them as rows, and the disk cache leaves them out (the header says the wisps are loading until bd answers). Blocker and dependent lookups still cross the split: a bead waiting on an open wisp stays blocked everywhere, and a wisp step waiting on a regular bead shows as blocked here. Detail on a wisp reads its deps, dependents and children from the wisp side.

- **Author:** `n` scaffolds a new `.formula.toml` in `~/tasks/.beads/formulas/`; `E` opens the selected one in `$EDITOR`. When the editor exits, the TUI runs `bd cook <formula>` (compile mode), reports the parse error in the footer if there is one, and reloads the preview.
- **Convert:** `t` on a `.formula.json` formula runs `bd formula convert` after a confirm naming the `<name>.formula.toml` it writes next to the JSON, keeping or deleting (`--delete`) the JSON, then relists the formulas. The confirm warns when that TOML exists: convert overwrites it without asking, and bd already loads it in place of the JSON (`bd formula list` keeps naming the JSON as the source).
- **Seed check:** `V` on a formula runs `bd mol seed <name>`, which resolves the name through bd's formula search paths and cooks it, and reports the result in the footer. Both run on the key only, never on tab open.
- **Distill:** `d` on an epic runs `bd mol distill` to turn ad-hoc work into a formula, then opens it for editing.
- **Pour / wisp:** `p` / `w` opens a form with one field per declared variable (defaults filled in), shows the `--dry-run` result, then creates it. Afterwards the same form sets the new root's parent, title and labels. `local-e2e.formula.toml` documents these three follow-up commands as a manual step that leaves a stray root when skipped, so the TUI does them as part of the pour.
- **Lifecycle:** `Q` squash, `B` burn (confirm, irreversible), plus stale molecules (an open root whose direct children are all closed, as `bd mol stale` counts them) flagged in the list and counted in the card. Wisps are never stale: all steps closed under an open root is how a wisp waits for its squash. Stale stays on direct children like `bd mol stale`, while the row's `done/total` counts leaf steps at any depth, so a stale root can read `2/5` when a closed child still holds open sub-steps. `S` stays the global sync key.
- **Wisp gc:** `X` picks abandoned (bd's default: open, idle over 1h, not blocked or in progress) or every closed wisp, lists the `bd mol wisp gc --dry-run` result, then deletes exactly those rows with `bd delete --force`, since `gc --force` would pick its set again at run time. gc takes no machine scope, so the list spans every machine.
- **Gates:** gate issues come in the same snapshot read (`--include-gates`) and sit in their own index next to the wisps, ephemeral or not: they are wait conditions, not work, so Backlog, Milestones, triage, hygiene counts and dispatch never list them, and they are never ready. An open gate still blocks its waiter in every tab (blocker chips, block chains, graph edges), and a formula's gate step stays a child of its molecule or wisp, so progress and descendant walks count it. The disk cache keeps every gate, so the cached draw keeps waiters blocked. The Gates section lists open gates whose waiters pass the machine filter (`H` adds closed ones). A gate's waiters are the issues with a blocking edge to it, and that edge lives on the waiter's row, so a gate with no waiter, or whose waiters are not in the snapshot, shows on every machine. The preview shows the await type and id, timeout, notify list (bd's `waiters`, addresses, not issues) and the issues it blocks. `G` resolves the selected gate (`bd gate resolve`, optional reason) after a confirm naming the waiters it frees; `T`, from a gate row, confirms and then runs `bd gate check` over every open gate on every machine, which closes the timer, bead and gh gates whose condition is met (calling `gh` for the gh ones) and leaves human gates open; `c` closes a gate like any issue. Add-waiter and `gate discover` are not wired.
- **Preview:** a formula shows its vars (name, required or default, and description in aligned columns; when they would crowd out the graph they collapse to a count and `v` swaps the graph for the full var table, scrolled with `J/K`) and a step DAG drawn with the Graph renderer (shared title prefix such as `local-e2e {{change}}: ` is trimmed); `h/l` moves between layers and `J/K` within a layer, falling through to the nearest box in another layer when the layer ends (`j/k` stay on the list). A molecule or wisp shows its live graph, with status lines under its title: progress (closed/total leaf steps), the steps in progress or hooked (else the next ready ones), the open gates it waits on and the steps they hold, the steps ready to resume after their gate closed (`bd mol ready --gated`: a ready step with a closed gate blocker, none while the root or a step is hooked), and the last activity. Rows with a resume candidate are tagged `resume` and the card counts them (`N to resume`). On a short pane the status lines give way from the bottom so the graph keeps a few rows. Closed wisps always list in their own Done wisps section (`H` only adds closed molecules and gates), and their preview adds the outcome under the status lines: the description of the digest `bd mol squash` left under the root, else the root's notes, else its close reason.
- **Status from the snapshot:** the status lines and row counts come from the snapshot, never from `bd mol progress/current/last-activity/ready`, whose reads would take the Dolt lock on every selection. They also differ from bd on purpose (checked in a scratch DB, bd 1.3.4): `mol progress` and `last-activity` count direct children only, so after a parallel bond the sub-molecule counts as one step and its own steps are missed (progress said 4 steps where `mol current` listed 5), and `mol current` calls a step behind an open gate ready. Here a step is a leaf work item at any depth, a sub-molecule is a container rather than a step, a gate is a wait condition rather than a step, readiness honours gate blockers, and the last activity spans every descendant.
- **Bond:** `+` on an open molecule or wisp picks a formula, or another open molecule of the same phase to join, then the bond type: sequential (bd spawns the other as its own root with a `blocks` edge on this one), parallel (attached under it) or conditional (`conditional-blocks`: runs only if this one fails). A formula's variables are asked for, the `bd mol bond --dry-run` result is shown, then `bd mol bond` runs. A formula bonded sequential or conditional gets a root without labels and `mol bond` takes none, so the TUI adds this host's `machine:` label with `bd update`, as a pour does. bd joins a wisp and a persistent molecule without re-phasing either, which leaves a synced row with a `blocks` edge on a wisp no other machine has, so the picker offers same-phase joins only.

## Out of scope for v1

Merge-slot, multi-DB switching, mouse clicks beyond the tab bar. Add when a real use shows up.
