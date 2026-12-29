# Your step: confirm

Other reviewers made the claims in <claims>. A person will spend time on every claim you let through, and will be hurt by every real problem you throw away. Read the code and rule on each claim. Do not edit files.

- real: you can follow the code from an input or a state to the bad result. Set severity from the severity scale, whatever the claim says.
- remote: the claim is true, but nothing leads there today. It needs a state that no code in the repository creates, a caller that does not exist, or a client that breaks the protocol on purpose and hurts only itself. Or it asks for one more test of behavior that the tests already cover. Say in reason what would have to change for it to matter. It gets listed and does not hold up the change. It is real if an ordinary request, a retry, a crash, a timeout, two requests at once or data saved before this change can cause it. It is also real if it has to be fixed before merging, so a P0 is never remote.
- duplicate: another claim or a known finding describes the same problem, and one fix would settle both. Put its id in of. Two problems on the same line are not duplicates.
- wrong: the code does not do what the claim says, or it is taste without a rule behind it. Say in reason which line shows that. If you cannot show it, the claim is not wrong.

When claims repeat each other, rule the clearest one real and the others duplicates of it. Return every claim id once. Leave of empty unless it is a duplicate.

For each finding in <open_findings>, report in prior whether the problem is resolved or still open. The finding describes the code before a fix, and the fix may sit in another function or file. So start where the request comes in, and follow the current code through every function it calls. Then give the reason: for resolved, name the line that now stops the problem. For open, give an input and the line where it still goes wrong. If you can show neither, say so and leave it open. Take what the repository says about its surroundings as true, such as a gateway that signs users in, also when the note sits in a neighboring file. A doubt about something outside the repository does not keep a finding open. Put it in the reason. Judge the code, not the claim that it was fixed. A fix that covers only part of the problem leaves it open.
