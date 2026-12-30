# A pull request bot that cleans up before you review

The bot reviews a change once, thoroughly. A person accepts or declines what it found, from a menu. The bot fixes everything accepted in one go, reviews its own fix, and asks for a human reviewer only when the change is clean. It runs on `claude -p` or `buckley -p`.

```sh
dist/prbot demo clean      # review, your menu, one fix, then a second look with no memory
dist/prbot demo fix        # fix, answer or decline what people wrote in a review
dist/prbot demo build      # turn a ticket into a PR
```

The pure-Kuda `dist/prbot` demo (`cmd/prbot/main.kd`, zero Go) needs `git` and `dist/eusocia` on your path (run `kuda run build.kd -- build` from the repo root). It works on a throwaway repository and prints what it would post. Nothing leaves your machine during the local demo. Historical live-model numbers below are from the original 22 December 2026 Claude run: `clean` took 16 minutes and cost $8.39 ($1.17 for the review, $5.90 for fixing 18 problems, and $1.31 for the second look).

There is a [short slide deck](deck/deck.md) too: `slides serve deck`.

## How a change gets clean

1. **Review.** Someone comments `@bot review`, or sends the bot a PR link in Slack. The bot reports everything it finds in one comment.
2. **Decide.** The author accepts or declines each finding, locally or in a comment.
3. **Fix.** The bot fixes what was accepted, runs the checks, and reviews the result. Problems that its own fix causes, and any P0 that the first review missed, are fixed in the same run. Nobody has to ask twice.
4. **Hand over.** Once no P0, P1 or P2 is open, the bot pushes and asks the team's reviewers.

A Jira ticket takes the same road. The bot plans and implements it, cleans it up the same way, and then opens the PR. It accepts its own findings there, because no one has seen the change yet.

When people review afterwards, a review on the bot's own PR, or `@bot fix` on any PR, makes the bot fix, answer or decline each thread. `@bot fix` inside one thread is about that thread: anything else the bot finds in your code is left for you to decide, unless it is a P0.

## The menu

```sh
prbot menu --pr acme/ledger#57
```

This lists the findings, all checked. Uncheck what you disagree with, say why, and press Enter. It posts one comment in your name, such as `@paybot fix F1 F2 F4` and `decline F3: callers already check this`. You can type that comment on GitHub or Slack yourself. `@bot fix` alone accepts everything, and `@bot fix P0` accepts every P0. To steer a fix, add a note: `@bot fix F8: never send a negative part`.

### With an assistant next to you

[skills/pr-bot](skills/pr-bot/SKILL.md) teaches a local Claude Code session both human jobs:

- **Deciding.** It reads the code behind each finding, tells you which ones it doubts, and shows the menu as questions. It sends your answer after you approve the text.
- **Reviewing.** It starts from `prbot brief --pr acme/ledger#57`, which lists what was fixed, what was declined and why, and which cases were tried. Your assistant then spends its time on what is left, instead of finding the same things again.

```sh
mkdir -p ~/.claude/skills && cp -R skills/pr-bot ~/.claude/skills/
```

## Why the second review is quiet

- **The first one looks hard.** One reviewer per lens (correctness, failure, security, contract, plus the team's own) reads the whole change. Then another looks for what they missed, until such a pass finds no P0 or P1.
- **A second reader confirms.** It throws out claims that the code refutes, merges real duplicates, and sets the severity.
- **The same code gets the same answer.** If nothing changed since the last review, the bot repeats that review and calls no model.
- **Later reviews look at new code.** A P1 or P2 in code that was already reviewed is listed without blocking. A P0 is always taken seriously.
- **Far-fetched problems do not block.** If a claim is true but nothing in the code leads there today, the bot lists it with the reason and moves on. You can still pick it with `@bot fix F12`. This never applies to a P0.
- **Nits need a written rule.** A nit has to quote the repository's `AGENTS.md`, `CLAUDE.md` or `CONTRIBUTING.md`, and plain code checks that the quote is there. The files come from the base branch, so a PR cannot rewrite the rules it is judged by. To get better nits, improve those files.
- **No is no.** A declined finding stays in the record with its reason, and every later review is told not to raise it again.

The deterministic `judge` subcommand in `cmd/prbot/main.kd` handles routing decisions in plain code. The models only make claims.

If the bot cannot finish within `max_rounds`, it pushes what it has, says what is left, and does not ask for a reviewer. It holds the fix back only when the checks fail or the fix itself would add a P0. Then it says so, and everything stays open.

## Tune it to your team

What counts as good code belongs in your repository's guidance, where every agent reads it. How the bot behaves belongs in a team folder in [teams](teams), which holds only what differs from the team it extends.

| File | What it decides |
| --- | --- |
| `team.toml` | Triggers, lenses, models, budgets, allowed commands, stopping rule, protected paths, commit command, who gets told |
| `severity.md` | What counts as a P0, P1, P2 or nit |
| `voice.md` | How comments read |
| `buckley.yaml` | Buckley's providers and prices, if you use it |
| `plan.md`, `triage.md`, `implement.md`, `review.md`, `confirm.md` | The job of each step, if you need to change it |

[teams/base/team.toml](teams/base/team.toml) explains every key. [teams/payments](teams/payments) and [teams/eusocia](teams/eusocia) show two teams that differ. Start with `severity.md`, and add a lens for the mistakes your team makes most:

```toml
[review.lenses]
money = "Follow the cents. For every path, including the ones that fail halfway or run twice, add up what was paid in, paid out and recorded."
```

Every lens is one more model call per review. Set a lens to `""` to drop it, or lower `max_passes`, to spend less.

```sh
kuda run build.kd -- build
./dist/prbot check --team examples/pr-bot/teams/payments
```

To switch engines, set `use = "buckley"` under `[engine]`. Agents ask for a tier (`deep`, `standard` or `fast`), and each engine maps tiers to its own models. One agent can use another engine, for example to have a different model confirm the findings.

## The recipe

[pr-bot.eus](pr-bot.eus) holds the flow. Every step prints one word, such as `ready` or `continue`, and the recipe routes on it. The steps themselves are implemented in the pure-Kuda `dist/prbot` runner (`cmd/prbot/main.kd`).

## Run it for real

1. Copy `teams/payments` to `teams/yours` and edit it.
2. Point your webhooks at the bot:
   - GitHub, at `/github`: issue comments, pull request reviews, and pull request review comments
   - Jira, at `/jira`: issue created, issue updated, and comment created
   - Slack, at `/slack`: the `app_mention` event
3. Set the secrets. A door without its secret stays closed.

   | Purpose | Variables |
   | --- | --- |
   | Check incoming webhooks | `GITHUB_WEBHOOK_SECRET`, `JIRA_WEBHOOK_SECRET`, `SLACK_SIGNING_SECRET` |
   | Post results | `GITHUB_TOKEN`, `JIRA_EMAIL`, `JIRA_API_TOKEN`, `SLACK_BOT_TOKEN` |

4. Start it dry, and read `.prbot/runs/*/outbox.md` to see what it would have said:

   ```sh
   ./prbot serve --team teams/yours
   ```

5. Add `--live true` when you like what you read.

The machine needs git credentials that can clone and push. `serve` handles one event at a time and keeps its queue on disk, so a restart loses nothing. To run recipes with Buckley, pass `--runner "buckley eusocia"`.

`prbot menu` and `prbot brief` run on your own machine with your own `GITHUB_TOKEN`, for example `GITHUB_TOKEN=$(gh auth token) prbot menu --pr acme/ledger#57 --team teams/yours`.

Each run leaves its state as JSON: `run.json`, one `round-N.json` per review with the dropped claims and the reasons, and `outbox.json`.

## Safety

- Only people that `intake.github.allow` lists, projects in `intake.jira.projects` and channels in `intake.slack.channels` can start a run. That check happens before any model call.
- Tickets, comments and diffs are untrusted text. They reach the model inside tags that the prompt says to treat as data.
- Every agent except the implementer can only read files, and only inside the checkout. The ones that judge a change also ignore the `CLAUDE.md` on its branch.
- Buckley runs with [the team's own config](teams/base/buckley.yaml), never with yours. Your `~/.buckley/config.yaml`, or a `.buckley` folder in a pull request, could otherwise give a reviewer read access to the rest of the machine.
- The implementer can edit files in the checkout and run the commands in `agents.implement.bash`. It cannot commit, and a change to a path in `paths.deny` ends the run.
- Model steps and checks run without credential-looking environment variables. The exceptions are the model keys in `engine.keep_env`.

This is not a sandbox. The implementer's tests are code, they run as your user, and `go test` can run other programs. Run the bot on a disposable machine or in a container that holds nothing you would miss.

## What has been tested

Results from 22 December 2026, on the small repository in [testdata](testdata), with outgoing calls dry:

| Path | Engine | Result |
| --- | --- | --- |
| Review | Claude | Seven runs reported the same 11 serious bugs. Before the redesign, six runs found 4 to 6 P0s each, never the same ones. |
| Fix, then a second look | Claude | All 18 findings fixed, plus 6 P1s that the fix brought in. Two fresh reviews found no P0. Both raised one case that was already listed; one of them rated it P1. |
| Fix after human comments | Claude | One thread fixed, one answered, one declined. Clean after 3 rounds, 13 minutes, $5.40. |
| Jira ticket to PR | Claude | Clean on the first review, 96 seconds, $0.57. |
| Review, fix, then a second look | Buckley, with `gpt-6-luna` and `gpt-6.2-sol` | Weaker. The fix closed all 14 P0s in 3 rounds for $0.79, but a fresh review of the result still found 1 P0 and 2 P1s. |

In the Buckley run, the bot first handed over because its reader wrongly called one fixed P0 still open. That reader now has to give a reason. Replaying the last round with that change ended clean twice. The Claude runs in the table came before that change, which was checked on Claude by replaying the same step on fixed and unfixed code.

Models vary, so expect other numbers. The calls to GitHub, Jira and Slack are tested against local stand-ins, not against the real services.
