# Tidegate

**Tidegate rolls configuration out the way careful teams roll out code: to a few servers, then more, and back by itself when something breaks.**

**[Live demo](https://ayushchanduka9.github.io/tidegate/)** · **[Video with sound, 94 seconds](https://ayushchanduka9.github.io/tidegate/demo.mp4)**

<a href="https://ayushchanduka9.github.io/tidegate/demo.mp4"><img src="docs/images/demo.jpg" width="720" alt="The fleet page during a rollout: three servers, one in each region, try the new version before the others"></a>

On 18 November 2025 a generated file doubled in size, reached every Cloudflare proxy within minutes, and took a large part of the web down. Google Cloud (12 June 2025) and Cloudflare again (5 December 2025) had the same pattern: code goes through canaries, while config goes everywhere at once. Tidegate replays those three outages against small services that fail the way the postmortems describe, with and without protection.

<!-- results:replays -->
| Replay | Mode | Servers exposed | Failed requests | Wrong answers | Time to recover |
| --- | --- | --- | --- | --- | --- |
| `bot-features` | push to all | 40 of 40 (100%) | 56,146 | 23,996 | 50.1 s |
| `bot-features` | tidegate, guards off | 4 of 40 (10%) | 200 | 139 | 7.0 s |
| `bot-features` | tidegate, full | 0 of 40 (0%) | 0 | 0 | never broken |
| `bot-features-v1` | push to all | 40 of 40 (100%) | 0 | 79,935 | 50.0 s |
| `bot-features-v1` | tidegate, guards off | 2 of 40 (5%) | 0 | 984 | 19.7 s |
| `bot-features-v1` | tidegate, full | 0 of 40 (0%) | 0 | 0 | never broken |
| `killswitch` | push to all | 40 of 40 (100%) | 11,996 | 0 | not within 60 s |
| `killswitch` | tidegate, guards and strata off | 20 of 40 (50%) | 372 | 0 | 32.7 s |
| `killswitch` | tidegate, guards off | 2 of 40 (5%) | 461 | 0 | 9.2 s |
| `killswitch` | tidegate, full | 2 of 40 (5%) | 505 | 0 | 10.1 s |
| `blank-policy` | push to all | 40 of 40 (100%) | 119,985 | 0 | not within 60 s |
| `blank-policy` | tidegate, guards off | 1 of 40 (2%) | 101 | 0 | 2.0 s |
| `blank-policy` | tidegate, full | 0 of 40 (0%) | 0 | 0 | never broken |
<!-- /results -->

40 servers with 50 requests per second each, watched for 60 seconds. "Guards off" removes the checks before the rollout, to test what is left when nobody foresaw the problem. Bake times are 20 times shorter than in production. In `bot-features`, "push to all" recovers when the generator happens to write a good file, as it did in reality. Exposure in "guards off" includes every bad file until the key freezes.

![A rollout that breaks one of two proxy versions, seconds before it rolls back](docs/images/rollout.jpg)

The line to look at is `killswitch` without strata: an ordinary canary misses a bug that lives on a tenth of the fleet.

## Try it

You need Docker.

```
make dev
```

Open http://localhost:8080, choose Sign in and pick a demo account. The demo has 164 servers in six services, and ten changes you can launch from the Overview page:

![The overview while four scenarios run](docs/images/fleet.jpg)

| Scenario | What goes wrong | How it ends |
| --- | --- | --- |
| A bug in the old version | One proxy version answers with errors | rolled back by the judge |
| One region loses payments | A provider that was switched off | rolled back by the judge |
| The process crashes at start | Division by a zero lifetime | rolled back, servers undo it alone |
| Slower, without a single error | Many times the latency | rolled back by the p99 check |
| One canary hurts everybody | A shared database is overloaded | paused, a person decides |
| A generated file grows fourfold | 240 entries where 200 fit | rejected; twice freezes the key |
| A required field is blank | A policy without a region | rejected by the schema |
| An urgent fix at night | Nothing, but it is in a hurry | waits for a second person |
| Two safe changes | Nothing | completed |

The same works from the command line:

```
docker compose -p tidegate exec -e TIDEGATE_TOKEN=local-demo-token-2 -e TIDEGATE_URL=http://tidegated-a:8080 sim tg publish edge/waf-rules examples/waf-rules-killswitch.json
```

A version that was rolled back is quarantined. Publishing the same file again does nothing until an approver releases it on the Config page. Scenarios stamp each launch with a new revision, so they can run again.

`make down` stops everything and keeps the data.

The [live demo](https://ayushchanduka9.github.io/tidegate/) is this dashboard without a server behind it. `make record` launches all ten changes on the running system and saves what the dashboard was told, second by second, and the site plays that back. `make video` films the running system in real time, timed to a narration. The narrator is an AI voice: [Spero-1](https://huggingface.co/cloud0day3/spero-1), an open speech model, reads the captions. It is licensed Apache 2.0, and so is [Qwen3-TTS](https://huggingface.co/Qwen/Qwen3-TTS-12Hz-1.7B-Base), which it builds on. The background music was made for this video.

## How it works

```mermaid
flowchart LR
  P[person or generator] -->|publish| C
  subgraph C[control plane, 2 or more replicas]
    G[guards] --> R[risk score] --> E[rollout engine] <--> J[judge]
  end
  C <-->|state, lease, compare-and-set| DB[(Postgres)]
  C -->|content by digest| B[(S3 or disk)]
  J -->|numbers per server| M[Prometheus]
  C <-->|mTLS stream| A[agent]
  subgraph S[every server]
    A -->|atomic symlink| F[current] --> APP[application]
    A -->|health probe| APP
  end
  APP --> M
```

1. **Guards** reject what a rule can recognise: a schema violation, a file much larger than the stable one, too many items.
2. **The risk score** picks how slow the rollout is. An LLM can add risk and never remove it. It is off by default.
3. **Wave 1** holds at least one server of every kind, for example of every proxy version. Later waves grow to 100%.
4. **The agent** on each server switches a symlink, watches the application, and goes back alone if it breaks. That works with the control plane switched off.
5. **The judge** compares servers on the new version with servers on the old one, at the same moment and per kind of server. Missing data never counts as good.
6. **The breaker** freezes a generated key that keeps producing bad files, and the bad version is quarantined.

Any replica can stop at any moment. Each step is a compare-and-set in Postgres, so another replica carries on where it was.

## Measured

<!-- results:numbers -->
| What | Result | Command |
| --- | --- | --- |
| False alarms | 1 of 120 harmless rollouts stopped | `tidegate-sim false-alarms` |
| Delivery of an approved 16 KiB version | p50 399 ms, p99 489 ms, slowest 490 ms, to 1,000 agents | `tidegate-sim fanout` |
| Takeover after the driving replica is killed | p50 5.0 s, slowest 5.4 s (lease 5 s); 0 of 10 rollouts skipped or repeated a wave | `tidegate-sim failover` |
<!-- /results -->

Harmless rollouts run on a fleet with 0.1% background errors. All 1,000 agents of the fan-out test are real agents with their own certificate and connection, in one process on one laptop.

### When a dependency disappears

<!-- results:faults -->
| Fault | Observed | Result |
| --- | --- | --- |
| Prometheus stops during wave 1 | PAUSED in wave 1 of 3 (inconclusive: error-rate in proxy_version=v1: metrics unavailable); after resuming: COMPLETED | as designed |
| Postgres is gone for 20 s during wave 1 | COMPLETED, 0 servers lost, every wave released exactly once: true | as designed |
| Every control plane replica dies while a bad config is on trial in wave 1 | the crashing server was healthy again after 2.0 s with no control plane; 1 wrongly answering server stayed on the bad config until a replica was back; then ROLLED_BACK in wave 1, all healthy: true | as designed |
<!-- /results -->

### When everybody comes back at once

<!-- results:storms -->
| Situation | Retry | All back after | Attempts | Refused |
| --- | --- | --- | --- | --- |
| 1,000 agents reconnect | full jitter | 29.2 s | 1000 | 0 |
| 1,000 agents reconnect | fixed 1s | 7.4 s | 3141 | 2141 |
| 2,000 servers restart, datastore serves 200 reads/s | fixed 1s | 95.1 s | 99,441 | 97,441 |
| 2,000 servers restart, datastore serves 200 reads/s | full jitter | 32.7 s | 8,507 | 6,507 |
<!-- /results -->

Jitter does not win everywhere. A thousand agents are no problem for this control plane, so with a fixed retry they are all back sooner, at the price of three times the attempts, most of them refused. Agents can afford to wait, because their servers keep running, so they use jitter anyway. When the target really is overloaded, as in the second case, everybody retrying in step takes about three times as long.

The control plane admits 200 new agents per second per replica and refuses the rest. The datastore is a model that refuses reads above its capacity. Real databases get slower for everybody instead, which is worse.

### Does the risk score work?

100 changes: 20 harmful ones modelled on public postmortems and 80 harmless ones. I wrote and labelled them myself, so treat this as a sanity check.

<!-- results:risk -->
| Order by | Harmful changes in the riskiest 20% | Harmful scored above harmless, all pairs | Same, on the same key |
| --- | --- | --- | --- |
| Random order | 4.0 of 20 | 50% | 50% |
| Plain score | 9.0 of 20 | 77% | 60% |
| Plain score and LLM review |  |  |  |
<!-- /results -->

The plain score knows which *keys* are dangerous. Between a good and a bad change on the same key it does little better than a coin. That is why it sets the pace of a rollout and never approves one. The LLM row is blank because I have not run it: `tidegate-sim risk --reviewer claude` makes 100 paid API calls.

## How it is tested

- **Simulated histories.** The real planner, state machine and breaker run inside a deterministic model of two replicas, a lossy network and crashing agents. 20,000 random histories, 12 million events, no broken rule. The same test plants eight bugs, such as removing the compare-and-set, and fails unless all eight are found. Run `make dst`.
- **Crashes.** The agent is killed at every durable step of applying a version and has to come back correct.
- **Access.** A server with the wrong certificate, name, environment or labels gets nothing, and each API role can do what it should and no more.
- **Real Postgres.** Races between 20 replicas, late reports and lease expiry, with the race detector on. Run `make test`.
- **Replays.** CI runs the `killswitch` outage against the real binaries, Postgres and Prometheus.

## Known limits

- It cannot catch a config that fails on input no canary server has seen yet.
- While the control plane is down, a server undoes what its own health probe can see. A config that gives wrong answers without crashing stays on the wave it reached until a replica is back.
- Small canaries with little traffic often end as INCONCLUSIVE, and then a person decides.
- Requests on one server are not independent, so the statistical test is an approximation. A minimum difference is required as well.
- A server names its own labels when it connects. A compromised one could claim other labels and read their keys. Putting the labels into the certificate would close that.
- Config arrives more slowly. That is the trade.
- In the last wave no server is left on the old version. The judge compares with the same servers before the rollout, which is weaker.
- A server with a combination of labels nobody had before, joining during a rollout, gets the new version in the last wave without a canary of its kind.
- The live demo can play back what was recorded and nothing else. Pausing, resuming and your own changes need the full system.
- The demo services are small programs written for this project. They imitate published failure modes and say nothing about the companies' real systems.
- All results come from one laptop. The [AWS deployment](docs/aws.md) is written and validated, and has never been applied.

## Find your way

| | |
|---|---|
| [internal/rollout](internal/rollout) | Waves, state machine, breaker. No I/O |
| [internal/judge](internal/judge) | Statistics and Prometheus queries |
| [internal/engine](internal/engine), [internal/store](internal/store) | Drives rollouts; every transaction |
| [internal/agent](internal/agent) | Trial, probe, undo, crash recovery |
| [sdk/go](sdk/go) | Reading config from an application |
| [sim](sim) | Fleet, replays, benchmarks, simulated histories |
| [web/recorded](web/recorded) | The recording behind the live demo, and the scripts that record and film |
| [docs/decisions](docs/decisions) | Why it is built this way, and what each choice costs |
| [docs/operations.md](docs/operations.md) | Running it, and what to do when it stops you |

The tables with measurements are written into this file by `tidegate-sim report` from the files in [bench/results](bench/results). `make replays` and `make bench` measure them again.
