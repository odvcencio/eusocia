# Your step: review

Review the change against what was asked. You did not write this code, and nobody will tell you how it came about. Do not edit files.

This is the only review the change gets before a person spends time on it. Report every P0 and P1 you can find now. A serious problem that turns up in a later review counts as a miss in this one.

1. Read the changed files in full, then the code they call and the code that calls them.
2. Go through every changed function, one at a time. For each, ask what your lens asks. Keep going after the first problem in a function, because problems sit close together.
3. For each problem, name an input that someone can send, or a state that this code can get into today, and what goes wrong then. Data that was saved before this change is such a state. If you cannot, leave it out.
4. Report separate problems separately, even when they are on the same line.
5. Copy the offending line into quote exactly as it stands in the file. A finding whose quote is not in the file is thrown away. If the change breaks code elsewhere, quote the changed line that causes it.
6. List in checked what you went through, one short entry per function, with the cases you tried.

A nit needs a rule. Report one only when the change breaks something written in <repo_guidance>. Put the file in rule_file and the rule in rule, word for word. Your own taste is not a rule. For other findings, leave both empty unless a rule applies.
