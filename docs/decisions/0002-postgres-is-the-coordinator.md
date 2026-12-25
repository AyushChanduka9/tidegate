# 2. Postgres is the coordinator

**Problem.** Two or more control plane replicas must drive one rollout without skipping or repeating a wave.

**Options.**
1. Leader election and trust in the leader. A leader that pauses for a long time and then continues still believes it leads.
2. Raft inside the control plane. Correct, and a second stateful system to operate.
3. Compare-and-set on every transition in the database that already holds the state: `UPDATE rollouts ... WHERE id = $1 AND state_version = $2`.

**Choice.** 3. A lease picks the replica that does the work, and only saves duplicate effort. If two replicas both believe they hold it, one of the two updates touches zero rows. The simulation test removes the compare-and-set and shows that this breaks the rules.

**Cost.** No rollout moves while Postgres is down. That is acceptable, because servers keep running the config they have: this system is not in the path of any request. It is also why one database zone is enough for the AWS demo.
