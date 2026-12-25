# 6. Silence is only evidence if we were listening

**Problem.** A server that stays silent for a while counts as lost, and too many lost servers roll a change back. After a control plane or database outage *every* server looks silent, so a naive check would undo healthy rollouts across the fleet as soon as it woke up.

**Options.**
1. A longer timeout. It only moves the problem.
2. Reset all timestamps at start. Several replicas would do that at different times, and a restart loop would hide servers that are really dead.
3. Count silence only after this replica has worked without interruption for longer than the timeout.

**Choice.** 3. `steadySince` restarts whenever a pass over the database fails. Until it is old enough, nobody can be declared lost.

**Cost.** A server that dies during a control plane outage is noticed one timeout later than usual.
