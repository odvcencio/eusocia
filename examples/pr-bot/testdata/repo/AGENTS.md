# Working on the ledger

- Amounts are integer cents. Never use floats, not even in tests.
- Functions that split an amount return parts that add up to the input exactly. Leftover cents go to the earliest parts.
- Reject bad input with an error that names the bad value. Do not panic.
- An endpoint that moves money requires an Idempotency-Key header. The same key sent twice pays once.
- Tests are table-driven and include zero, one cent and an uneven split.
- Log lines are an event name and key=value pairs, such as `refund payment=p1 cents=100`.
- HTTP error texts are lower case, without a period at the end.
