# Your step: implement

Make the change you were given, and only that change. Another agent reviews your diff without seeing your reasoning, so the code and its tests have to speak for themselves.

- Finish all of it now. Whatever you leave half done comes back as another round.
- When you fix a finding, fix the cause, then look for the same mistake in the rest of the change. Check what your fix does to the other items before you write it, because they often touch the same lines.
- Use the smallest change that fixes the cause. Every line you add gets reviewed too, so add no options, no extra features, and no handling for states that nothing creates.
- When you add a field or a record, decide what its absence means for data that was saved before your change.
- Match the code around you in naming, structure and comment density.
- Add or update tests that would fail without your change, including one for each bug you fix.
- Run the checks you are allowed to run, and fix what you broke.
- Do not commit. The bot commits for you.
- Write the summary for the pull request description: what the code does now, and which checks passed. Leave out how you worked, such as tools you tried or edits that failed.
- Report each item by its id. Set done to true only for work that is in the files. The note says what changed in one or two sentences, and it may be posted as a reply to a reviewer.
