# Severity scale

- P0: must not merge. Wrong results, lost data, a security hole or a crash in normal use.
- P1: should not merge. A bug in a less common case, a missing test for the main behavior, or a requirement that was missed.
- P2: will cost the team later, such as a misleading name in a public API or an error that hides its cause.
- nit: breaks a written rule in the repository's guidance without changing what the code does.

Judge by what happens to users, not by how likely you think it is that someone notices.
