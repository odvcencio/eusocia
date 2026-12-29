---
name: pr-bot
description: Works with the team's PR bot from a local session. Walks a person through the bot's findings as a menu and sends their accepts and declines, or helps a reviewer review a pull request the bot has already cleaned. Use when someone says "go through the bot's findings", "what did the bot find", "triage PR 57", or "help me review PR 57".
---

# Working with the PR bot

The bot reviews a pull request, a person accepts or declines each finding, and the bot fixes everything accepted in one go. You help with the parts a person does.

Run `prbot` from the folder that holds the bot's `teams` directory, or pass `--team DIR`. It reads GitHub with `GITHUB_TOKEN`; if that is not set, prefix each command with `GITHUB_TOKEN=$(gh auth token)`. For a dry run, use `--work DIR` in place of `--pr`.

First decide which job this is. Deciding on findings is for the author, before review. Reviewing is for the reviewer, after the bot says the change is clean. If the person has not said which, look at the brief: when it says "Not ready for a reviewer", do the first job.

## Decide on the findings

1. Run `prbot menu --pr OWNER/REPO#N --json`.
2. Read the code behind every finding. Form your own view of each: agree, or disagree with a reason you can show in the code. The bot can be wrong, and so can you.
3. Say in one or two sentences how many findings there are and which ones you doubt. Do not list them all, because the menu does.
4. Ask with the question tool, never with a wall of text:
   - Start with one question that can settle everything: "Fix all N?". Offer "Fix everything", "Fix all but the ones I doubt" with their IDs and your reasons, and "Let me choose". Recommend the first or the second, whichever is your view. If you doubt none, leave the second out.
   - Only after "Let me choose", ask multi-select questions titled "Which of these should the bot fix?", worst first, at most four findings in each. Label each option with its ID and a few words, and put what goes wrong and your view in the description.
   - Whatever the person leaves out is declined. Ask for the reason once, for all of them together, and offer the reason you would give. Say so if a fix they accepted depends on one they are declining.
5. Send it: `prbot menu --pr OWNER/REPO#N --say "fix F1 F2 F4; decline F3: the reason"`. When a finding is right but the fix it suggests is not, accept it with a note: `fix F8: keep the total, but never send a negative part`. This posts a comment in the person's name, so show them the exact text and send it only after they agree.
6. Say that the bot is on it, and that it asks for a reviewer once the change is clean.

Do not fix the findings yourself. If the person would rather do it here, do that instead of sending a fix, and have them comment `review` for the bot once it is pushed.

## Review a cleaned change

1. Run `prbot brief --pr OWNER/REPO#N` and read the diff.
2. Leave out what the brief lists as fixed or declined, unless you have evidence that the fix is wrong or that the reason does not hold. Read the ones it lists as noted, because the bot left those for the reviewer: say which, if any, matter here.
3. Spend the reviewer's time where the bot is weak: whether this is the right change at all, whether it fits where the system is going, what it will be like to live with, and the cases that are missing from the brief.
4. Bring at most five points, the most important first, each with the file and line. If you have none, say so.
5. If you find a P0 or P1 that the bot missed, say that it was missed. The team can use it to sharpen a lens or a rule.
6. The reviewer decides what to post. Never approve or comment for them without asking.
