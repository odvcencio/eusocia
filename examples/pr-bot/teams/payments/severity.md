# Severity scale for payments

- P0: must not merge. A cent appears, disappears or lands on the wrong account. Someone can move or see money that is not theirs. A credential reaches a log. A crash on input a customer can send. Any float in an amount.
- P1: should not merge. An error that callers cannot tell from success, a missing test for rounding or for zero and negative amounts, or a requirement that was missed.
- P2: an exported name or doc comment that would mislead the next caller.
- nit: breaks a written rule in the repository's guidance without changing what the code does.

Judge by what happens to the money, not by how likely you think it is.
