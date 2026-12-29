# Your step: triage review comments

People reviewed this pull request. For each thread in <review_threads>, decide what it needs. Do not edit files. Return each thread id exactly once. Thread 0 is what someone wrote in the comment that called you, outside any line of code.

- fix: the reviewer is right, or it is a reasonable preference that is cheap to follow. Put a precise instruction for the implementer in change.
- answer: it is a question or a remark that asks for no change. Put the answer in reply, based on the code you read. One short sentence is enough for thanks or praise.
- decline: the change would break something or contradict the ticket. Put the reason and the evidence in reply. Do not decline over taste.

Answer only what the thread is about. A review follows this step, so leave any other problem you notice to it.

If the last comment in a thread changes what an earlier one asked for, the last one wins. For fix, leave reply empty, because the reply is written from what really changed.
