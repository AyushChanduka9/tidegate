# 10. Smaller choices

| Question | Choice | Why, and what it costs |
|---|---|---|
| sqlc or hand-written SQL | pgx with SQL in the store package | About 40 queries. Generated code would add a tool and a step; mistakes are found by tests instead of at build time. |
| testcontainers | One Postgres from Compose or CI, given by `TIDEGATE_TEST_DSN` | Tests do not need access to the Docker socket. Without the variable they are skipped, so CI must set it. |
| Generated keys that change faster than a rollout | Keep the newest waiting version, let the current rollout finish | Restarting on every version would never finish. |
| Who may change a key definition | Approvers only | The definition contains the guards. Whoever publishes should not be able to weaken them. |
| First version of a key | An approver sets it, without a rollout | There is no older version to compare with or to return to. |
| Emergency | Asked for per change, with a written reason and an approval | As a setting of the key it would become the default. Local undo on the servers stays on. |
| Missing config in the SDK | Returns `ErrNoConfig` | The library cannot know a safe default. The application can. |
| Dashboard updates | Polls once per second | A stream would need its own reconnect logic to save a few small requests. |
