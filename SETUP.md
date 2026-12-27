# Logos

**When one coding agent stops, the next one continues the work.** Logos is a
local-first memory and continuity layer that Claude Code, Cursor, Codex and your
own agents share over MCP. It runs on your machine, against a vault of markdown
files you own, and uploads nothing unless you say so.

On a handoff suite built for this — 32 scenarios, nine memory systems, one
machine — Logos passes **84.4%** and the next best system passes 46.9%. Every
real system retrieves about equally well. What separates them is whether the
agent that resumes gets the *current* answer, or gets it sitting next to the
stale one it replaced.

```
Claude Code  ──▶  checkpoint  ──▶  Logos  ──▶  resume  ──▶  Cursor
                                (your vault)
```

> **Memory is the product, and continuity is the proof.** Chat assistants forget
> you the moment a session ends. Logos doesn't — and the test of that is not
> whether it can find an old note, it is whether an agent that has never seen
> your project can continue one that did.

Markdown is truth. `.logos/index.db` is a cache you can delete and rebuild. If
this project dies, you keep a vault.

> **Formerly brain.** Logos was developed as `brain`. Since 0.5.0 the old names
> are no longer read — not the `brain` command, `BRAIN_*` variables, an
> unrecorded `~/brain` vault or a `.brain/` directory — and logos says so on
> stderr, naming the fix, whenever it finds one. `logos migrate` moves a `~/brain` vault
> to `~/logos`, leaves `~/brain` as a link to it, and re-pins the hosts that
> named the old path (`--dry-run` shows the plan first); see
> [Moving a 0.4 vault](#moving-a-04-vault).

---

## Install

```sh
brew install coder8124/tap/logos-mcp && logos setup    # macOS and Linux
npm i -g @noeton/logos && logos setup                  # Windows
```

Prefer Homebrew where it runs. It installs a real binary, so hosts launch Logos
directly rather than through a package runner that reaches the registry on every
start. The formula is `logos-mcp` from the `coder8124/tap` tap — a bare `brew
install logos` installs Logos Bible Software — and the command it installs is
still `logos`. Update with `brew upgrade logos-mcp`, not `logos update`: hosts
are wired to brew's `opt` path, which survives the upgrade.

Windows has no Homebrew, so there the route is
[@noeton/logos](https://www.npmjs.com/package/@noeton/logos) from npm. Either way
there is no Go toolchain, no clone and no build — the npm package carries a
prebuilt binary for your platform (~5 MB over the wire: the platform packages are
gated on `os` and `cpu`, so you fetch one of the five, not all of them).

**Claude Code needs nothing extra.** `logos setup` installs the Logos plugin
itself when Claude Code's CLI is on your PATH, and updates it when it is older
than your logos. The plugin is not just the MCP server. It also installs a
**SessionStart hook** that puts the last handoff in front of the model before it
does anything, which is the difference between continuity that works and
continuity that works when the model remembers to ask for it. Plus a `/handoff`
command and a skill that teaches it to check `before_you_try` before proposing.

One click, for the other hosts:

[![Add to Cursor](https://img.shields.io/badge/Add%20to-Cursor-000000?style=flat-square&logo=cursor)](cursor://anysphere.cursor-deeplink/mcp/install?name=logos&config=eyJjb21tYW5kIjoibnB4IiwiYXJncyI6WyIteSIsIkBub2V0b24vbG9nb3MiLCJtY3AiLCJzZXJ2ZSJdfQ==)
[![Add to VS Code](https://img.shields.io/badge/Add%20to-VS%20Code-007ACC?style=flat-square&logo=visualstudiocode)](vscode:mcp/install?%7B%22name%22%3A%22logos%22%2C%22command%22%3A%22npx%22%2C%22args%22%3A%5B%22-y%22%2C%22%40noeton%2Flogos%22%2C%22mcp%22%2C%22serve%22%5D%7D)

<details>
<summary>Other ways in</summary>

```sh
# From source, if you have Go
git clone https://github.com/Coder8124/logos ~/src/logos && cd ~/src/logos
go build -o bin/logos ./cmd/logos && ./bin/logos setup

# Or a release binary — no runtime at all
# github.com/Coder8124/logos/releases
# On macOS, a binary downloaded in a browser is quarantined and Gatekeeper
# refuses to run it. Clear the flag once before the first run:
xattr -d com.apple.quarantine ./logos
```

Wiring a host by hand needs no install whatsoever, because `npx` resolves the
binary on demand:

```json
{
  "mcpServers": {
    "logos": {
      "command": "npx",
      "args": ["-y", "@noeton/logos", "mcp", "serve"]
    }
  }
}
```

That config is portable between machines, which an absolute binary path is not.

On native Windows, npx is a batch file that a host cannot launch directly;
use `"command": "cmd"` with `"args": ["/c", "npx", "-y", "@noeton/logos", "mcp", "serve"]`.
`logos setup` writes that form for you.

If you would rather not let setup touch Claude Code, install the plugin by hand
from inside it. It runs the `logos` binary and does not carry one, so install
logos by one of the routes above first:

```
/plugin marketplace add Coder8124/logos
/plugin install logos@logos
```

</details>

`setup` picks a vault (`~/logos` unless you say otherwise), finds your local
model runtime and offers to pull anything missing, runs the first index, then
**shows you which agents it would wire and asks before touching any of them**:

```console
$ logos setup

  vault      /Users/you/logos   (created)
  runtime    Ollama at http://localhost:11434/v1
  embedding  nomic-embed-text ✓
  model      gemma3:4b ✓

  index      0 notes, 0 edges

  hosts
    each of these will be pointed at:
      /Users/you/go/bin/logos mcp serve
      LOGOS_VAULT=/Users/you/logos

    Claude Code      →  claude mcp add --scope user
    Claude Desktop   →  ~/Library/Application Support/Claude/…
    Cursor           →  ~/.cursor/mcp.json
    Codex            →  codex mcp add

  wire 4 host(s)? [Y/n] y

    Claude Code      ✓  registered
    Claude Desktop   ✓  registered
    Cursor           ✓  registered
    Codex            ✓  registered

  checking it works
    handshake        ✓  server answered initialize
    tools            ✓  continuity tools advertised
    round trip       ✓  checkpoint written and recovered through resume
    vault            ✓  written to /Users/you/logos, and cleaned up
```

That last block is the point: **registering a server and having a working
integration are not the same thing.** Setup becomes the host for one round trip
— writes a checkpoint, reads it back through `resume`, confirms the markdown
landed in the vault it just configured, then deletes it. A host pointed at the
wrong vault passes a handshake perfectly while knowing nothing, and that is the
failure worth catching.

`logos doctor --integration` re-runs it any time.

`--host cursor` wires exactly one; `--dry-run` prints the plan and writes
nothing; `--vault ~/notes` points elsewhere; `logos mcp install` re-runs just
the wiring. All safe to run twice — an existing entry is updated, never
duplicated, other MCP servers in those files are left alone, and anything edited
gets a `.logos-backup` beside it.

Where a host ships its own registration command (Claude Code, Codex) logos uses
it, so their config format stays their problem. Claude Desktop, Cursor, Cline,
Devin, GitHub Copilot, opencode and Amp get their JSON merged instead, and
Grok Build gets its `[mcp_servers.logos]` table written into `config.toml`.
Grok Build is wired once it has run — its `config.toml` or `sessions/` is
there. A `grok` command alone is not taken for it, because the community
grok-cli installs one too.

Hosts differ in how much they can do, and setup names the tier beside each one:

| tier | hosts | what you get |
| --- | --- | --- |
| **plugin** | Claude Code | the server, the skills, and hooks that restore and record on their own |
| **MCP + session hooks** | Cursor, Codex | the server, plus a session-start hook that opens a new session with your last checkpoint |
| **MCP only** | everyone else | the tools, when the model chooses to call them — say "resume this project" |

The hooks go in `~/.cursor/hooks.json` and `~/.codex/hooks.json`, merged into
whatever is already there with a `.logos-backup` beside it. Codex will not run a
hook nobody has agreed to: approve it in its `/hooks` first.

**No model runtime is required.** Every continuity tool — `checkpoint`,
`resume`, `note_progress`, `before_you_try` — is markdown and SQL, and works
with nothing installed. Retrieval falls back to BM25, which for code
(identifiers, error strings, paths) is the right tool rather than a consolation.

A 274 MB embedding model adds paraphrase-tolerant search if you want it. The
chat tiers are only for `logos search --answer` and the nightly dream pass — nothing an
MCP host calls ever touches them, so a coding agent needs none of it. Ollama,
LM Studio, Jan and Msty are auto-discovered if present.

```sh
logos doctor --probe                # which models load, and honour JSON schemas
logos index                         # re-sync after editing the vault by hand
logos search --answer "what did I decide about pricing?"
```

Want something to point it at? `./scripts/seed-demo-vault.sh` builds a synthetic
vault (`~/vaults/kestrel`) with interlocking constraints — a BOM that doesn't
close, a factory missing yield, a schedule with a critical path — so you can ask
hard questions that have findable answers and tell retrieval from autocomplete.

### Moving a 0.4 vault

A vault made before the rename lives in `~/brain`. Once 0.4 has recorded it as
this machine's vault it keeps working there, and one command moves it:

```sh
logos migrate --dry-run             # the plan; nothing is changed
logos migrate --yes                 # do it
```

It moves `~/brain` to `~/logos` with every session and checkpoint in it,
leaves `~/brain` as a link so anything still naming the old path finds the
vault, records `~/logos` as this machine's vault, and re-pins each host that
named `~/brain`. It copies each host config it rewrites aside first, as
`<config>.logos-backup`. Running it again finishes a move that stopped partway,
and says so when there is nothing left to do. Restart any open agent sessions
afterwards: a running session still has the old path.

Then run `logos doctor`. In 0.4.9, a Claude Code that had both the Logos plugin
and a 0.4 `brain` entry comes out of the move with the vault registered twice,
and the leftover entry keeps whatever binary the old one ran, which may be a
0.4 `brain` build. One command fixes both. It leaves the plugin as the only
registration:

```sh
logos mcp install --host claude-code --yes
```

Logos reads `.logos/` inside the vault, never `.brain/`. While a vault still
has `.brain/`, logos says so on every run. Its settings — model config, ingest
consent — are the `.json` files at its top level; the index rebuilds. Inside
the vault, `mkdir -p .logos && cp -n .brain/*.json .logos/` keeps them, then
delete `.brain/`. Not `mv .brain .logos`: the first logos command creates
`.logos/`, and a move after that nests `.brain/` inside it, where nothing reads
it.

If a host was wired by 0.4.0–0.4.2, its config pins the vault as `BRAIN_VAULT`,
which 0.5.0 does not read. `logos doctor` names that host;
`logos setup --vault <that path>` re-pins it.

### Removing Logos

```sh
logos mcp uninstall                 # every host found; --host NAME for one
```

It takes the logos entry (and a 0.4 `brain` entry) out of each host's config,
backs up any config it changed, and says what it removed. It never touches the
vault: your memory stays in `~/logos` until you delete it yourself.

Then remove whichever way you installed it:

```
/plugin uninstall logos@logos       # the Claude Code plugin, inside Claude Code
npm uninstall -g @noeton/logos      # if you installed it globally with npm
rm ~/.local/bin/logos               # a release or source build — wherever you put the binary
```

---

## Does it actually work?

Two benchmarks, both reproducible from this repo, both run entirely locally.

**Retrieval.** On LongMemEval-S, Logos 0.5.12 puts a session that holds the
answer in the top 5 for 97.9% of questions and in the top 10 for 99.1%; every
session needed for the answer is in the top 5 for 88.7%. The vector alone finds
one in the top 5 for 90.6%. That is the 470 questions that have an answer; the
other 30 ask about something that never happened. The ranking was tuned on 231
of them, and the 239 it was not tuned on score 97.5% at 5 too.

**Question answering.** Logos 0.5.8 retrieving, and a local model (flint,
through Ollama) reading and judging, scored 81.8% (95% CI 78–85) on the 367
LongMemEval-S questions outside temporal-reasoning, which this run left out.
The judge gave a verdict on 363 of the 367. Multi-session is the weakest type
at 68.3%: every evidence session was retrieved for 76.0% of those questions,
and at least one for 99.2%. This run comes from a separate harness that is not
yet public, so unlike the other two it cannot be rerun from this repo.

**Continuity.** A suite built here, because nothing existing measured handoff:
32 hand-authored scenarios, nine memory systems, one machine, same embedding
model throughout.

```
system                pass  fidelity  carry   leak  signal
logos                84.4%    85.9%   89.1%  16.7%   88.9%
mempalace            46.9%    71.9%   82.8%  58.3%   22.2%
recency-window       46.9%    68.8%   84.4%  83.3%   22.2%
full-dump            46.9%    68.8%   84.4%  83.3%   22.2%
letta                43.8%    67.2%   82.8%  83.3%   22.2%
mem0                 43.8%    67.2%   82.8%  83.3%   22.2%
vector-rag           43.8%    67.2%   82.8%  83.3%   22.2%
static-file           6.2%    22.7%   22.7%   0.0%    0.0%
none                  0.0%     6.2%    6.2%   0.0%    0.0%
```

Retrieval is not the differentiator — every real system carries 82–89% of the
required facts. The gap is **leakage** (returning the superseded price next to
the current one) and **signal** (saying *this was tried*, *this changed*,
*nothing on record covers that*). A scenario passes only when it clears all
three bars, because a system that returns the right fact *and* the stale one it
replaced has handed the next agent a coin flip.

On the durability family — write, delete every rebuildable artifact, read again
— logos scores **100%** and every other system scores **0%**.

It loses too: arithmetic, recency-conflict and multi-hop are 0%, and temporal
ordering is 0% for every system measured — retrieval is not computation, and no
amount of it turns "which came first" into an answer. Full numbers, method and
caveats in
[docs/continuity-benchmark.md](docs/continuity-benchmark.md).

```sh
go run ./cmd/logos bench continuity --logos-only
```

---

## The history you already have

A new vault is empty, and that is not the same as starting from zero: the agents
on this machine have been writing transcripts all along. `logos import --from transcripts` reads
them.

```sh
logos import --from transcripts --dry-run   # what is there, from Claude Code and Codex
logos import --from transcripts             # turn it into candidates you review before promoting
```

Every checkpoint also records how many turns the host's transcript held when it
was written, so each line in it can be walked back to the conversation it came
from. `logos transcript <checkpoint-slug>` prints only the turns since the
previous checkpoint of the same session, from the vault's archive first and the
host's own file second, and says which it read. If both are gone it says "the
transcript is gone" and exits non-zero. A resume or `before_you_try` that shows
a ruled-out line adds `source: turns 41-63 of session abcdef12, logos transcript
<slug>` when the turns are known. `logos recall --transcripts <query>` is a
keyword search over archived transcripts; it runs only when asked and its
results are quoted as untrusted data.

Nothing is promoted without you: ingest fills a review queue, and the facts in it
enter the vault only when you accept them. `logos setup` says how many sessions
it found, on the machines that have any.

---

## Lending the memory to other agents

`logos mcp serve` exposes the memory over the **Model Context Protocol** — the
same protocol Claude Desktop, Claude Code, and Cursor speak, and one any
application can build on. Newline-delimited JSON-RPC 2.0 over stdio.

### Which agents work today

`logos setup` detects and wires every row marked yes. The "wired" rows get a
config their host documents, but nobody has yet run the round trip inside them. Everything in the
second group speaks MCP, so logos should work once pointed at it — but nobody
has confirmed it, and "should work" is not a claim this project makes about
itself.

| Agent | Status | Wired by `logos setup` | How | Verified |
|---|---|---|---|---|
| **Claude Code** | supported | yes | `claude mcp add --scope user` | ✅ handshake + round trip |
| **Codex** | supported | yes | `codex mcp add` | ✅ handshake + round trip |
| **Cursor** | supported | yes | merges `~/.cursor/mcp.json` | ✅ handshake + round trip |
| **Claude Desktop** | supported | yes | merges `claude_desktop_config.json` | ✅ handshake + round trip |
| Cline (VS Code, Cursor, Windsurf) | wired | yes | merges the extension's `cline_mcp_settings.json` in each editor | ❓ **help wanted** |
| Cline CLI | wired | yes | merges `~/.cline/data/settings/cline_mcp_settings.json` | ❓ **help wanted** |
| Devin for Terminal | wired | yes | merges `~/.config/devin/mcp_config.json` (user scope) | ❓ **help wanted** |
| GitHub Copilot CLI | wired | yes | merges `~/.copilot/mcp-config.json`, or `$COPILOT_HOME/mcp-config.json` when set | ❓ **help wanted** |
| GitHub Copilot in VS Code | wired | yes | merges VS Code's user `mcp.json` (`servers`) | ❓ **help wanted** |
| opencode | wired | yes | merges `~/.config/opencode/opencode.json` (`mcp`), or `opencode.jsonc` when that is the one there | ❓ **help wanted** |
| Amp | wired | yes (macOS, Linux) | merges `~/.config/amp/settings.json` (`amp.mcpServers`) | ❓ **help wanted** |
| Grok Build | wired | yes | writes `[mcp_servers.logos]` in `~/.grok/config.toml`, or `$GROK_HOME/config.toml` when set | ❓ **help wanted** |
| Aider | not possible | no | Aider has no MCP client | — |
| Windsurf | planned | not yet | manual JSON below | ❓ **help wanted** |
| Roo Code | planned | not yet | manual JSON below | ❓ **help wanted** |
| Zed | planned | not yet | manual JSON below | ❓ **help wanted** |
| Gemini CLI | planned | not yet | manual JSON below | ❓ **help wanted** |
| JetBrains AI | planned | not yet | manual JSON below | ❓ **help wanted** |
| Continue.dev | planned | not yet | manual JSON below | ❓ **help wanted** |

"Verified" means `logos doctor --integration` passes against it: the host
launches the server, completes the MCP handshake, writes a checkpoint, reads it
back through `resume`, and the markdown lands in the vault that was configured.
Anything less is registration, not integration — and a host pointed at the wrong
vault passes a handshake perfectly while knowing nothing.

### Adding an agent

This is the most useful contribution to the project, and it is genuinely small.
A host is four fields in [`internal/setup/hosts.go`](internal/setup/hosts.go):

```go
{
    Name:   "Windsurf",
    Detect: func() bool { return exists(inHome(".codeium", "windsurf")) },
    Where:  func() string { return inHome(".codeium", "windsurf", "mcp_config.json") },
    Register: func(s Server) (Outcome, error) {
        return mergeJSON(inHome(".codeium", "windsurf", "mcp_config.json"), s)
    },
}
```

`mergeJSON` already handles the hazards — it parses before writing, refuses a
malformed file rather than replacing it, backs up to `.logos-backup`, preserves
every other MCP server in the file, and writes atomically. If the host ships its
own registration command, prefer `viaCLI` so its config format stays its problem.

Then run `logos doctor --integration` and open a PR with the output. If it
passes, the row moves up. `internal/setup/setup_test.go` has the fixtures.

If your host is not listed at all: logos talks plain MCP over stdio, so the
manual config below works anywhere, and a report that it did is worth as much as
a patch.

```json
{
  "mcpServers": {
    "logos": {
      "command": "/absolute/path/to/bin/logos",
      "args": ["mcp", "serve"],
      "env": { "LOGOS_VAULT": "/absolute/path/to/vault" }
    }
  }
}
```

Both paths must be absolute. A host launches the server from a directory nobody
chose, so a relative `LOGOS_VAULT` resolves somewhere you will never look — and
logos will appear to work while knowing nothing.

**No model runtime is required.** Every continuity tool below — `checkpoint`,
`resume`, `note_progress`, `before_you_try` — is markdown and SQL, and works with
nothing installed. Retrieval falls back to BM25, which for code (identifiers,
error strings, paths) is the right tool rather than a consolation. A 274 MB
embedding model adds paraphrase-tolerant search if you want it.

Sixteen tools in two families, plus `ingest_harvest` and `ingest_distil`:

**Memory** — *what do you know about X.* `remember` (returns a receipt saying
whether it created a fact or corroborated one it already had), `recall`,
`list_memories`, `correct` (replaces a wrong memory and keeps the old one in its
history), `forget`, `pin_memory`, `exclude_memory`, `memory_diff`,
`list_projects`. `recall` also searches every decision, dead end, open question
and problem in the project's checkpoints, one at a time, and says when each was
recorded and by which checkpoint.

**Continuity** — *where were we.* `context`, `resume`, `note_progress`,
`checkpoint`, `handoff`, `before_you_try`, `why`. `context` puts the recorded
matches for its task first; asked a question they answer, it returns them
without the last checkpoint, which `resume` still gives.

Claude Code loads tool definitions only when it needs them. A host that sends
every definition with every request pays for all of them on every turn: about
4.5k tokens. `"args": ["mcp", "serve", "--tools", "continuity"]` (or
`LOGOS_TOOLS=continuity` in `env`) serves the nine an agent uses mid-task —
`remember`, `recall`, `context`, `resume`, `before_you_try`, `why`,
`note_progress`, `checkpoint` and `handoff` — plus `ingest_harvest` and
`ingest_distil`, because only an agent can distil what `logos import --from transcripts` harvests.
That is about 3.7k tokens. The six it drops are curation, and each has a
terminal equivalent under `logos memory` or `logos show --projects`.

### Seeing it work

Every write tool returns a receipt — `✓ Logos · stored in logos — memory #41`,
`✓ Logos · checkpoint saved to logos` — and the agent is asked to repeat it to
you in its own words, because most hosts collapse a tool result to one grey
line. If your agent has gone quiet about it, you can look for yourself:

| Host | Show the tool calls |
| --- | --- |
| Claude Code | `Ctrl+O` toggles full tool output; `claude --verbose` starts that way; `/mcp` lists servers and their health |
| Claude Desktop | the tool call is a disclosure triangle in the message; click it |
| Cursor | tool calls expand in the chat pane |

Worth doing once, on the first day. A memory layer you cannot see working is
indistinguishable from one that is silently broken, and the second one is
common enough that the doubt is reasonable. `logos doctor` answers the same
question from outside the agent, with counts.

Setting `LOGOS_ANNOUNCE=off` turns the `✓ Logos ·` marker off for anyone who
finds it noisy. It changes the decoration, not what the tools report.

### The intercept

`resume` hands an arriving agent the last checkpoint. That covers the dead end
from yesterday, on the project it is already working on. It does nothing for the
one from March, on a project nobody mentioned, recorded by an agent that no
longer exists — because nobody thinks to search for the thing they are about to
suggest.

`before_you_try` is the other direction. The agent is about to propose
something, and the tool interrupts:

```console
$ logos tried "switch to a plastic frame to save weight"

## This has been tried

One recorded dead end already bears on "switch to a plastic frame to save weight".

- **Switching to a plastic frame — fails the drop test at 1.2m** — tried by
  claude, 3mo ago · `sessions/kestrel-one/20260521-142207-claude`

Before proposing this, say that it has been tried and what happened. If you still
think it is right, say what is different now — a dead end recorded under other
constraints is evidence, not a verdict.
```

It searches every dead end in the vault, across all projects, including findings
left in working notes by an agent that died before it could check in. A recorded
failure is evidence, never a veto, and rulings from a different project are
flagged as possibly not transferring.

The mechanism is a morning's work. The two years of accumulated *we tried that*
is not — which is the part that compounds.

In Claude Code the plugin also brings a ruling to the edit it bears on. Before
an agent edits a file that a recorded dead end names, a pre-tool hook adds one
line beside the edit — who ruled it out, when, and whether the file has changed
since — once per file per session, and nothing when no ruling names the file.
It never blocks the edit, and `logos stats --usage` counts how often it spoke. This
needs a host with pre-tool hooks: Cursor, Codex and the MCP-only hosts get
nothing at edit time, and reach the same rulings through `before_you_try`.

### Why is this code like this?

`before_you_try` fires on a proposal. `why` fires on a **file** — the other
moment an agent is about to act on history it cannot see.

`git blame` answers who changed a line and when. It structurally cannot answer
why, because the reasoning was in a pull request nobody kept, a thread that
scrolled away, or the head of someone who left. So the same three approaches get
re-attempted every eighteen months by people with no way of knowing they were
attempted before.

```console
$ logos why internal/memory/vaultstore.go

internal/memory/vaultstore.go — 1 checkpoint(s)

─── 14 Mar 2026 · claude · memory-store
    while: make the vault write durable
    ruled out:  keeping vectors in the markdown — the file stops being human-editable
    decided:    flush() returns an error now, because a memory that reached
                SQLite and not the vault reported success
    → sessions/memory-store/20260314-091120-claude
```

Every checkpoint already records which files were touched, right next to the
decisions and dead ends. Nothing was querying it — the join existed in the data
and not in the code.

Path matching is deliberately loose: an agent writes whatever path it had in
hand, a person asks with whatever their shell completed, and requiring those to
match exactly would mean the lookup almost never fires. `vaultstore.go`,
`./internal/memory/vaultstore.go` and an absolute path all resolve.

The claim is deliberately modest, and the output says so: this reports what was
written down while the file was touched, **not** an explanation of the code. A
decision nobody recorded is not here, and a file with no history is reported as
"nothing was recorded" rather than as evidence the code is arbitrary.

### The handoff

This is the thesis made mechanical. An agent works, checkpoints, and shuts down;
a different agent — a different *product* — calls `resume` and continues without
anyone re-explaining anything.

```sh
logos note kestrel-one "re-quoted the waveguide; no movement under 10k units"
logos checkpoint kestrel-one --agent claude --next "quote the single-mic line"
logos resume kestrel-one            # from Cursor, from Codex, from anywhere
```

The organising idea is **working tree = SQLite, commits = vault**. A running
agent scribbles working notes into the cache — cheap, frequent, disposable, lost
on rebuild by design. `checkpoint` commits that state to a markdown note in
`sessions/<project>/`, which the indexer then embeds and edges into the graph
for free. Delete `.logos/` and the checkpoints survive, because the file *is* the
record.

The field that earns its keep is **"didn't work."** Anyone can restate the goal;
the expensive knowledge is the three approaches already ruled out, and it is
exactly what dies with a session.

`context(task, project, budget)` assembles everything bearing on a task — the
last checkpoint, uncommitted working notes, the project dossier, the actual prose
of relevant notes, notes reached one hop through your own links, memories with
provenance, and open commitments — spent against a token ceiling, cited by
source, and honest about what it had to leave out.

---

## Embedding it in your own agent

MCP is for hosts you don't control. If you're writing the agent yourself, import
the engine directly — same vault, same files, no subprocess and no protocol.

```sh
go get github.com/Coder8124/logos@latest
```

Releases before the rename were published as `github.com/Coder8124/brain`;
asking for that path at a newer version fails with a module path mismatch.
Working against a local checkout instead:

```sh
git clone https://github.com/Coder8124/logos
# then, in your go.mod:
#   require github.com/Coder8124/logos v0.0.0
#   replace github.com/Coder8124/logos => ../logos
```

```go
b, err := logos.Open("/path/to/vault", logos.WithAgent("my-agent"))
if err != nil {
    log.Fatal(err)
}
defer b.Close()

// Starting a task: what did the last agent leave behind?
c, _ := b.Resume("kestrel-one")
fmt.Println(c.Render())        // drop straight into a system prompt

// About to propose something: has it already been ruled out?
approach := "re-quoting the waveguide to bring the BOM down"
if ruled, _ := b.Tried(approach, "kestrel-one"); len(ruled) > 0 {
    fmt.Println(logos.Explain(approach, ruled))
}

// Finishing: commit where you stopped. Failed is the field that earns its keep.
b.Note("kestrel-one", "re-quoted the waveguide; no movement under 10k units")
b.Checkpoint(logos.Checkpoint{
    Project: "kestrel-one",
    Failed:  []string{"re-quoting the waveguide — no movement under 10k units"},
    Next:    "quote the display driver alternatives",
})
```

The rest of the surface is `Context`, `Remember`/`Recall`/`Forget`, `Search`,
`Ask`, `History`, `Projects`, `Index`, and `ServeMCP` if you'd rather serve the
tools than call them. `examples/handoff` is the whole thing end to end: one agent
works and stops, another opens the same vault and continues.

`logos.WithoutEmbedding()` skips model discovery outright, which is what you want
in CI.

Everything else stays under `internal/` on purpose. The exported surface is what
an agent actually uses, so the retrieval, budgeting and consolidation internals
can change without breaking you; the domain types are aliases for their internal
definitions, which makes them part of the contract rather than a copy that drifts.

---

## The command surface

```text
logos setup [--vault DIR] [--yes] | --uninstall connect logos to every agent here, or undo it
logos note [project] <what you did>             record progress; uncommitted until checkpoint
logos checkpoint [project] [--handoff who]      commit where you stopped, into the vault
logos resume [project]                          pick up where the last agent left off
logos context <task> [--project p] [--budget n] everything bearing on a task, or the answer to a question
logos tried <approach> [--project p]            has this already been ruled out?
logos why <file>                                what was being decided when it was touched
logos search <q> | search --answer <q>          query what it knows, or answer from it
logos show [project] [--history|--plans|--graph|--projects|--continuity|--since-last]
                                                one project on one screen, and its views
logos stats [--usage|--memory]                  patterns, usage, what your memory leans on
logos memory [add|correct|forget|log|recall|dream|loop|...]  persistent memory and its timeline
logos transcript <checkpoint-slug>              the transcript turns a checkpoint came from
logos recall --transcripts <query>              keyword search over archived transcripts
logos review [--candidates|--connections]       accept or reject what waits for your yes
logos import --from claude-mem|claude-md|cursor-rules|claude-auto-memory|basic-memory|transcripts|git
logos export --to basic-memory [--dir DIR]       write memories as Basic Memory notes
logos watch [--log]                             follow what agents record as it happens
logos project <name> | rename <old> <new>       a project's dossier, or rename one
logos config announce|auto|think|deny|prompt|key|activity   settings
logos index [--watch]                           sync the vault into the cache and embed
logos doctor [--verbose] [--probe]              health; --verbose adds runtimes and tiers
logos update                                    update to the latest release
```

`logos help all` lists every form, the plumbing hooks run, and the old
spellings (`logos ask`, `logos sessions`, `logos dream`, …), which still work
for now and say on stderr what replaced them.

Environment: `LOGOS_VAULT` (default `~/logos`), `LOGOS_MODEL`, `LOGOS_EMBED`,
`LOGOS_AGENT` (the name recorded in the session trail, default `cli`),
`LOGOS_RUNTIME` (an OpenAI-compatible base URL to use instead of probing
localhost, or `off` for no model runtime at all).

---

## How it works

Nothing is observed. The only things in your vault are things an agent
explicitly wrote there — a checkpoint, a note, a memory the `remember` MCP
tool filed. Everything an agent proposes as a memory lands in quarantine
first; nothing is written that you haven't accepted, via `logos review`.

Retrieval is hybrid: BM25 and vectors fused by reciprocal rank fusion, then
expanded one hop through the graph — because the note your own link says is
relevant is often the one whose words never match your query.

```
vault/
  daily/  people/  projects/  topics/
  sessions/<project>/<timestamp>-<agent>.md      # checkpoints
  sessions/<project>/uncommitted.md              # notes not yet checkpointed
  memories/<kind>.md                             # what it knows about you
  memories/pending.md                            # proposed, awaiting `logos review`
  .logos/                                        # index.db, config — do not sync
```

Everything above `.logos/` is the record, including the memories:

```console
$ logos memory add "I prefer terse replies with no preamble"
$ rm -rf $LOGOS_VAULT/.logos && logos index
+1 ~0 -0 =0 · embedded 1 · 1 notes, 0 edges, 2 memories
$ logos memory
  [1] (fact  sal 0.70 · conf █████ 0.90) I prefer terse replies with no preamble
```

Same ids, same confidence. `memories/<kind>.md` is a plain bullet list — edit a
line to correct a fact, delete one to forget it, then reindex.

### Sharing a vault with a team

Because the vault is a directory of markdown, git is the sync layer, the
history, and the conflict resolution — nothing in Logos duplicates any of
that. Put the vault in a repo, and:

- `.logos/` is a disposable cache, so `logos index` keeps it out of every
  commit — it adds `.logos/` to the vault's `.gitignore` itself, and says so
  the first time it does.
- Memory arrives the way code does: a teammate's `logos memory add` becomes a
  line in `memories/<kind>.md`, and it reaches you the same way their code
  changes do — commit, push, pull, or a pull request if that's how the repo
  works.
- `git pull`ing in someone else's checkpoints, notes or memories is enough by
  itself. `logos index` rescans the whole vault on every run, so new markdown
  that appeared on disk between runs — from a pull, not just from Logos — is
  picked up the next time it runs, with no separate "import" step.
- Logos never runs git for you. Not staging, not committing, not pulling. The
  vault is yours to sync on your own terms — a plain repo, a private fork, a
  sync tool that watches the directory — and Logos only ever reads and writes
  the markdown.

Model tiers run T0 embeddings (137M) through T2 synthesis (8–24B) locally; T3 is
cloud, BYOK, opt-in, off by default. Extraction uses constrained decoding rather
than tool-calling — small local models are unreliable at tool schemas and
near-perfect with a JSON schema enforced at the sampler.

### Checking that nothing leaves

`logos doctor --egress` lists every address this logos can contact, and when:
the model runtime (the localhost ports it probes, or `LOGOS_RUNTIME`, flagged
when it names another machine), GitHub for `logos update`, the runtime's model
download during `logos setup`, the daily plugin update Claude Code runs for
it, and the agent hosts' own CLIs that `doctor`, `setup`, `mcp install`,
`mcp uninstall` and `migrate` start. It ends by
saying there are no others. The T3 cloud tier is listed with its state; no
command in this version calls it.

Don't take the list's word for it:

```console
$ lsof -i -a -c logos -c claude      # open connections, while a session runs
$ HTTPS_PROXY=http://127.0.0.1:9 HTTP_PROXY=http://127.0.0.1:9 logos resume
```

The second runs a command with every non-loopback request sent to a port
nothing listens on, so anything that tried to leave would fail; the local
runtime is still reached, because loopback bypasses the proxy. A firewall that
asks per connection, such as Little Snitch or LuLu, shows the same thing for
as long as you leave it on.

The repository checks it on every change. A unit test pins the four files
that can open a connection to the ones `--egress` accounts for, and the chaos
tier runs the CLI and every MCP tool behind a proxy that refuses anything
bound off the machine, and fails if it sees a single request.

### Opening the vault in Obsidian

The vault is a folder of markdown, so Obsidian opens it as it is: *Open folder
as vault* and pick `~/logos`. Nothing needs converting, and either side can
edit while the other is open. Run `logos index` after editing by hand, or turn
on `logos config auto config index on`.

- **What you will and won't see.** Obsidian hides folders whose names start
  with a dot, so `.logos/` (the index) never shows. Logos skips them too, so
  Obsidian's own `.obsidian/` and `.trash/` are never indexed. `activity/` and
  `usage/` hold `.jsonl` files, which Obsidian lists only with *Detect all file
  extensions* on.
- **Links.** Logos reads `[[note]]`, `[[note|shown text]]`, `[[note#heading]]`,
  `![[embed]]` and `[[note.md]]` as Obsidian resolves them: by note name,
  whatever folder the note is in. It does not read markdown links,
  `[text](note.md)`. If *Use [[Wikilinks]]* is off in Obsidian, the links it
  writes reach Logos as text, not as graph edges.
- **Frontmatter.** `aliases` may be a list or a single value, and files with
  Windows line endings are read the same as any other. A checkpoint's
  `relations` is a list of fields, which Obsidian's *Properties* panel cannot
  edit; use source mode to change it. Its `[[project]]` link names the project,
  not a note, so Obsidian shows it as unresolved. Creating that note is
  harmless.
- **Memories.** Each line in `memories/<kind>.md` ends in an
  `<!-- logos id=… -->` comment, which reading view hides. Edit the text before
  it and leave the comment alone: it is how the line keeps its id, confidence
  and history.

---

## Repository

```
logos.go         the public API — what an embedding agent imports
engine/          its implementation, one level down to keep the root readable
enginetest/      that API exercised from outside, as an embedder sees it
examples/        runnable embeddings, starting with the handoff
cmd/logos/       the CLI — one engine, two front ends
internal/        index, memory, session, contextpack, deadend, graph, setup,
                 dream, secretary, router, mcpserver
chaos/           fault injection: SIGKILL mid-write, full disks, racing processes
bench/           Python adapters for the systems logos is scored against
docs/            the benchmark, plus per-subsystem notes
systemmd/        design, credits, and the prompt agents are given
scripts/         demo vault seeding, MCP probe
```

Tests run with `go test ./...`. The chaos tier is opt-in and slower:

```sh
go test -tags chaos ./chaos
```

It kills the binary mid-checkpoint forty times, fills a real disk image to
ENOSPC, and races processes on one vault — the failures that only appear when
the kernel is involved.

Further reading: [systemmd/CREDITS.md](systemmd/CREDITS.md) for prior work that
shaped the ideas.
