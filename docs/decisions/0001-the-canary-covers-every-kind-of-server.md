# 1. The canary covers every kind of server

**Problem.** A random 1% canary says "looks fine" when a bug exists only on a minority of servers. That was the Cloudflare outage of 5 December 2025: a valid switch broke only the old proxy version.

**Options.**
1. Random percentage of the fleet.
2. Percentage per group, where a person defines the groups.
3. Percentage per *stratum*: every distinct combination of labels that the key lists, for example `proxy_version`. Wave 1 holds at least one server of each.

**Choice.** 3. The judge also compares inside each stratum, because a fleet average hides a problem that affects a tenth of the fleet.

**Cost.** Many labels mean many strata, so a large wave 1 and little traffic in each comparison. The key owner has to choose labels that matter. A server that joins during a rollout with a label nobody had before cannot be in wave 1 any more; it gets the new version in the last wave, and the last wave has no control group.
