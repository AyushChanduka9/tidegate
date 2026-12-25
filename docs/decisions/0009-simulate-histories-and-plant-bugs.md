# 9. Simulate histories, and plant bugs

**Problem.** The dangerous bugs are in orderings: a late report, a stale replica, a crash between two writes. Example-based tests cover the orderings I already thought of.

**Choice.** The planner, the state machine and the breaker do no I/O. A test runs the real code inside a model of two replicas, a lossy network and crashing agents, drives it from one random seed, and checks the rules after every event. One seed always gives the same history.

A checker that finds nothing proves little, so the test also runs eight versions with one safety mechanism switched off each, and fails unless every one is caught.

It found something I had missed: a server of a brand-new kind that joins during a rollout cannot be covered by wave 1 any more (note 1).

**Cost.** Postgres is a model here: a compare-and-set and a unique index. Tests against a real Postgres check that it gives those two guarantees.
