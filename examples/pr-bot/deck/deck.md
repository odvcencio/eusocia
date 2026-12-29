---
title: Clean before you review
theme: swiss
offline-required: true
transition: none
---

```yaml
id: opening
layout: title
class: cover
```

# Clean before you review.

The bot finds everything once. You say yes or no. It fixes the lot, and only then asks for a reviewer.

<div class="scale" aria-label="P0, P1 and P2 are fixed or declined before a person reviews. Nits may stay."><span class="sev p0">P0</span><span class="sev p1">P1</span><span class="sev p2">P2</span><span class="stopline">a person starts here</span><span class="sev nit">nit</span></div>

<!-- Everything left of the line is settled before a reviewer opens the PR: fixed, or declined by a person with a reason. Nits may remain. The code is in examples/pr-bot in the Eusocia repository. -->

---

```yaml
id: problem
```

# Six reviews, six different lists

<div class="grid">
<div class="gr head"><span></span><b>Before: six reviews</b><b>Now: seven</b></div>
<div class="gr"><span>Anyone can refund anyone’s payment</span><p><i class="hit"></i><i class="hit"></i><i class="hit"></i><i class="hit"></i><i class="hit"></i><i class="hit"></i></p><p><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i></p></div>
<div class="gr"><span>Cents get lost in rounding</span><p><i class="hit"></i><i class="hit"></i><i class="hit"></i><i class="hit"></i><i class="hit"></i><i class="hit"></i></p><p><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i></p></div>
<div class="gr"><span>Two refunds at once overwrite each other</span><p><i class="hit"></i><i class="hit"></i><i class="hit"></i><i class="hit"></i><i class="hit"></i><i class="hit"></i></p><p><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i></p></div>
<div class="gr"><span>The login token is written to the log</span><p><i class="hit"></i><i class="hit"></i><i class="hit"></i><i class="hit"></i><i class="hit"></i><i class="hit"></i></p><p><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i></p></div>
<div class="gr"><span>The second refund is recorded, never paid</span><p><i class="hit"></i><i class="hit"></i><i class="hit"></i><i class="hit"></i><i class="miss"></i><i class="hit"></i></p><p><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i></p></div>
<div class="gr"><span>A retry counts twice</span><p><i class="hit"></i><i class="hit"></i><i class="hit"></i><i class="miss"></i><i class="miss"></i><i class="hit"></i></p><p><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i></p></div>
<div class="gr"><span>A huge amount passes the limit</span><p><i class="miss"></i><i class="miss"></i><i class="hit"></i><i class="hit"></i><i class="miss"></i><i class="miss"></i></p><p><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i></p></div>
<div class="gr"><span>A negative amount is accepted</span><p><i class="miss"></i><i class="miss"></i><i class="miss"></i><i class="miss"></i><i class="hit"></i><i class="miss"></i></p><p><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i></p></div>
<div class="gr"><span>A failed payout counts as paid</span><p><i class="miss"></i><i class="miss"></i><i class="miss"></i><i class="miss"></i><i class="hit"></i><i class="miss"></i></p><p><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i></p></div>
<div class="gr"><span>An unreadable amount answers “ok”</span><p><i class="miss"></i><i class="miss"></i><i class="miss"></i><i class="miss"></i><i class="hit"></i><i class="miss"></i></p><p><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i></p></div>
<div class="gr"><span>A zero payment pays out garbage</span><p><i class="miss"></i><i class="miss"></i><i class="miss"></i><i class="miss"></i><i class="hit"></i><i class="miss"></i></p><p><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i><i class="hit now"></i></p></div>
</div>

Whatever one review misses, a later one brings up as news.

<!-- Real runs on 22 December 2026, on one small PR with planted bugs. Each dot is a review that reported the problem. Two causes. A single pass misses things. And our own code made it worse: it merged findings that sat close together, so it threw away two or three real P0s per review. The seven reviews on the right use the new search and the fixed merge. -->

---

```yaml
id: flow
```

# One round trip, then a person

<div class="steps">
<div class="stp"><b>Review</b><span>Several readers, then a search for gaps, then a second opinion on every claim.</span><em>bot</em></div>
<div class="stp you"><b>Decide</b><span>Accept or decline each finding from a menu.</span><em>author</em></div>
<div class="stp"><b>Fix</b><span>Everything accepted, in one go. It reviews its own fix and cleans up after itself.</span><em>bot</em></div>
<div class="stp you"><b>Review</b><span>Is this the right change? The rest is settled.</span><em>reviewer</em></div>
</div>

It starts from a PR comment, Slack or a Jira ticket. For a ticket, the bot writes the change first and opens the PR when it is clean.

<!-- For a Jira ticket there is no menu, because nobody has seen the change yet. The bot accepts its own findings and fixes them before it opens the PR. If people comment later, the bot fixes, answers or declines each thread. -->

---

```yaml
id: menu
```

# You decide from your own terminal

<div class="term">
<p class="said">Your Claude has read the code behind all 19 findings and run a few of them.</p>
<p class="ask">Which of these should the bot fix?</p>
<p class="opt on"><b>F13 GET moves money</b><span>The method is never checked, so GET /refunds pays out. Agree: answer 405.</span></p>
<p class="opt on"><b>F14 weak Refund test</b><span>The one case divides evenly and misses lost cents. Agree.</span></p>
<p class="opt"><b>F16 Refund has no error</b><span>Negative or over-large amounts look like valid splits. Agree.</span></p>
<p class="sent">@paybot fix F1 F2 … F15 F17; decline F16 F18 F19: not in this PR, follow up later</p>
</div>

Your answer is a PR comment in your name. No assistant? `prbot menu` works alone, and so does typing the comment.

<!-- From a real session with the pr-bot skill, shortened. The assistant forms its own view first. In this session it said F9 was rated too high, and it warned that a fix we accepted overlapped with F16, which we declined. -->

---

```yaml
id: fix
```

# It does not bring you its own mess

<div class="trace">
<p>One “@paybot fix” on the demo PR</p>
<div class="rounds">
<div class="round"><b>You accepted</b><span class="sev p0">12 P0</span><span class="sev p1">3 P1</span><span class="sev nit">3 nits</span></div>
<span class="then">all 18 fixed in one pass</span>
<div class="round"><b>Its own check found</b><span class="sev p1">6 P1</span></div>
<span class="then">fixed too, before pushing</span>
<div class="round"><b>Two fresh reviews found</b><span class="none">No P0.</span><span class="none">One far-fetched case, which the bot had already listed.</span></div>
</div>
</div>

Fixing 18 problems at once stirs up a few new ones. Those are the bot’s to find, not yours.

<!-- A real run on 22 December 2026. The two fresh reviews had no memory of the first one. Both raised the same case, a payment provider that crashes in the middle of a call. One said it can wait and the other called it a P1. That is how much two good reviews still differ. In an earlier run, with earlier prompts, the fix caused a real P0: many small refunds would all have gone to the first payer. The bot caught it before pushing. If it cannot get clean within its round limit, it says what is left and does not ask for a reviewer. -->

---

```yaml
id: quiet
```

# Why the second review is quiet

| When… | the bot… |
| --- | --- |
| nothing changed since the last review | repeats that review and calls no model |
| two claims describe one bug | merges them, but never because they are close together |
| a claim does not hold up in the code | drops it before you see it |
| you declined something | keeps the reason and leaves it alone |
| a P0 turns up in code it had already read | fixes it in the same run and marks it as late |
| a P1 or P2 turns up there | lists it without blocking |
| a problem is real, but nothing leads there today | lists it with the reason, unless it is a P0 |

<!-- Models make claims, and plain code decides. The judge step is a pure function with table tests. The first row matters most: asking again about the same code only rolls the dice. -->

---

```yaml
id: rules
```

# Nits come from your rules, not from taste

<div class="rule">
<div><small>AGENTS.md, on the main branch</small><p>HTTP error texts are lower case, without a period at the end.</p></div>
<div><small>handler.go:22</small><p><code>http.Error(w, "No such payment.", …)</code></p></div>
<div><small>F18, nit</small><p>The not-found text has a capital letter and a period.</p></div>
</div>

:::columns
:::col "In your repository"
What good code looks like: `AGENTS.md`, `CLAUDE.md`, `CONTRIBUTING.md`. No written rule, no nit.
:::
:::col "In the team folder"
How the bot behaves: what counts as a P0, which lenses it uses, its models and budgets, and who gets asked.
:::
:::

<!-- Code checks that the quoted rule is really in the file. The file comes from the base branch, so a PR cannot rewrite the rules it is judged by. Want different nits? Change the guidance, and every other agent benefits too. -->

---

```yaml
id: brief
```

# The reviewer’s AI starts where the bot stopped

:::columns
:::col
```text
prbot brief --pr acme/ledger#57

Reviewed up to commit 4f1c2ab.
No P0, P1 or P2 is open.

Declined by a person
- F18 nit handler.go:22 …
  Reason: follow up later

Found and fixed
- F1 P0 handler.go:20 …

Cases the last review tried
- Refund: 0, 1, uneven …
```
:::
:::col
**No repeats.** Fixed and declined findings stay settled, unless there is new evidence.

**Better questions.** Is this the right change? Does it fit where we are going? Which case did nobody try?

**Five points at most.** The most important first, and the reviewer decides what to post.
:::
:::

<!-- Without this, a reviewer's assistant finds the same things again and the author hears everything twice. The skill in skills/pr-bot covers both jobs, deciding and reviewing. -->

---

```yaml
id: locked
```

# `claude -p`, with the doors locked

:::columns
:::col
```sh
claude -p \
  --restricted --safe-mode \
  --tools "Read,Grep,Glob" \
  --permission-prompts none \
  --strict-mcp-config \
  --json-schema "$SCHEMA" \
  --max-budget-usd 1.50 \
  < prompt.txt
```
:::
:::col
**A PR cannot instruct its reviewer.** Safe mode ignores the CLAUDE.md on the branch.

**No tokens in reach.** Model steps run without the GitHub, Jira and Slack credentials.

**No free text to parse.** The answer fits the schema or the step fails.

**Or Buckley.** One line of team config switches the engine. The recipe does not change.
:::
:::

<!-- This is a reviewer's command, shortened. It is not a full sandbox: tests that the implementer runs are code, and they run on the host. Use a disposable machine or container for the bot. -->

---

```yaml
id: start
```

# What it costs, and how to start

:::columns
:::col "One demo PR, on Claude"
| Step | Time | Cost |
| --- | --- | --- |
| Review | 2 min | $1.17 |
| Fix, with its own checks | 12 min | $5.90 |
| Second look, no memory | 2 min | $1.31 |

Only the first two run on a real PR. Fewer lenses or passes cost less.
:::
:::col "Start this week"
1. Copy `teams/payments` and rewrite `severity.md` with your team.
2. Write the rules you repeat in reviews into `AGENTS.md`.
3. Run it dry on a few real PRs, and read what it would have said.
4. Turn on posting.
:::
:::

<!-- The demo PR is small, about 60 lines, but it was full of bugs, and most of the cost is in fixing them. Expect a cleaner PR to cost less and a bigger one to cost more. The second look is there to check the bot. It is not part of the normal flow. -->
