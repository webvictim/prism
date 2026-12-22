# Moving to the central Beams tenant

Most of the company is moving to the central Beams tenant, the shared
staff tenant. It has MCP servers connected, the Git integration and
single sign-on, and a beam started there can use all of them. Moving
prism there is one command, with the tenant's address from the
announcement of the move:

```bash
brew upgrade prism
prism move <central tenant>
```

It shows what will change and asks before doing anything. It takes about
a minute, most of it the sign-in and a test beam.

## What it does

1. **Logs you in** to the tenant with `tsh login`. This opens the sign-in
   page in your browser, and is skipped if you're already logged in there.
2. **Checks the tenant serves the LLM apps** (`anthropic` and `openai`)
   to your account, and lists their models.
3. **Checks you can use Beams** there.
4. **Proves it end to end**: it starts a test beam, sends one small request
   to each app through it, and removes it.
5. **Switches prism over**: your own login instead of tbot, and every
   session recorded in Beams. Your old config is backed up first.
6. **Restarts prism** on the same port, once nothing is in flight, so
   anything pointed at prism keeps working. The beams it was running on
   your old cluster are ended first. Agent sessions running
   through prism lose their connection, so pick a quiet moment.
7. **Checks the restarted prism** is recording.

If a check in steps 1 to 4 fails, **nothing has changed**: prism is still
on your old cluster, working as before, and the message says which check
failed.

To see the plan without changing anything:

```bash
prism move <central tenant> --dry-run
```

## What's different afterwards

- **Your own login, not tbot.** Nobody can create a bot on the central
  tenant. Logins there last at most 8 hours. When yours runs out, sessions
  that already have a beam carry on, and new ones are paused: your agent
  shows a link that logs you in again. prism notifies you up to an hour
  before.
  From a terminal, `prism login` does the same, and `prism claude` (and
  the other launchers) log you in before the agent starts.
- **Every session is recorded in Beams**, one beam per agent session,
  ended after two hours unused and summarised about 15 minutes later. For
  a pull request, `prism beam link --pr` prints the section to add; the
  `prism-beams` skill teaches your agents to do it themselves.
- **The models may differ.** `prism models` lists what the tenant serves.
  OpenCode and Pi gain the new models at their next launch;
  `prism setup opencode --overwrite` (or `prism setup pi --overwrite`)
  also drops models only your old cluster served.
- If you set `anthropic_test_model` or `openai_test_model` for your old
  cluster and the tenant doesn't serve it, the move tells you to unset it.

## Going back

The move prints the exact command, which puts the old config back:

```bash
prism beam end --all; cp ~/.config/prism/config.json.bak ~/.config/prism/config.json && prism down && prism up
```

Your old cluster's bot and the local tbot directory are left as they
were, so going back works. Once you're sure you won't, remove the bot on
the old cluster: the move prints the `tctl` command.

## Flags

| Flag | What it does |
| --- | --- |
| `--dry-run` | Print the plan and change nothing. |
| `--yes` | Don't ask before switching. Needed when there's no terminal to ask on. |
| `--no-test` | Skip the test beam (step 4). The checks before it still run. |

## Moving to another cluster

`prism move` works for any cluster, not only the central tenant, and
always ends on your own login. Only the central tenant switches recording
on, because policy there requires it. Anywhere else, such as a Beams
tenant of your own, prism keeps your `beam_mode` and `beam_roles` as they
are: with recording off, the move skips the Beams checks and the test
beam (steps 3 and 4), and `prism setup beams` switches it on later. To
use tbot on the new cluster instead of your login, set it up there as
usual (`prism tbot bootstrap --proxy <cluster>`).
