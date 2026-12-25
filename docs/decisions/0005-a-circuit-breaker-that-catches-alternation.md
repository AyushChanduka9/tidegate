# 5. A circuit breaker that catches alternation

**Problem.** The original design froze a generated key after two failed versions *in a row*. In the outage it was modelled on, the generator alternated between good and bad files. A strict alternation resets that counter every time, so the breaker would never open.

**Options.**
1. Two in a row.
2. A failure rate over a time window. It needs a traffic assumption: a key that changes once a week has no useful rate.
3. Two in a row, or three failures among the last ten outcomes.

**Choice.** 3. The last ten outcomes are stored as text, such as `SFSF`, which is easy to read during an incident.

Not every rollback counts. "We could not tell" and "a person aborted" are not evidence against the generator. If they counted, a Prometheus outage would freeze every generated key in the company.

**Cost.** A generator that is wrong a quarter of the time will be frozen sooner or later, and a person has to unfreeze it. I think that is right.
