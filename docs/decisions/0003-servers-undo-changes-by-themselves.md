# 3. Servers undo changes by themselves

**Problem.** A bad config can break the network or the control plane, and then no "roll back" command arrives.

**Options.**
1. The control plane orders every rollback.
2. The agent starts each new version on trial, watches the local application, and goes back without asking anybody.

**Choice.** 2, for everything a health probe can see. The control plane handles what a single server cannot see, such as a wrong answer that is served successfully.

The agent writes a trial marker to disk and syncs it *before* it switches the symlink. After a crash at any point, the marker tells the next start that this version was never confirmed. A test kills the agent at every durable step.

**Cost.** A version that fails for an unrelated reason during its trial is blamed anyway. The agent errs towards the old version. `current` is a symlink on a local disk, so applications must read a file, which is the lowest common denominator on purpose.
