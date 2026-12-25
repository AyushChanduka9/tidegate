# Operations

## Labels Tidegate needs in Prometheus

The judge asks for numbers *per server*, grouped by the label `tg_instance`. Its value must be the agent's `--instance`. Real applications do not know that name, so add it while scraping:

```yaml
relabel_configs:
  - source_labels: [__meta_ec2_tag_tidegate_instance]
    target_label: tg_instance
```

Counters should start at zero. A series that appears with 500 errors already in it looks to Prometheus like no increase at all.

Scrape at least four times per bake. With a 15 s interval, bakes under a minute give INCONCLUSIVE.

## What to do when

| You see | It means | Do |
|---|---|---|
| Key is **frozen** | A generated key failed 2 times in a row, or 3 times in its last 10 versions | Fix the generator. Then `tg unfreeze KEY --reason ...`. The next published version rolls out; versions from the frozen time stay on record and do not start by themselves |
| Rollout **paused**, "inconclusive" | Too little traffic, or Prometheus had no data | Check Prometheus. Then `tg resume ID`, which bakes the wave again, or `tg abort ID` |
| Rollout **paused**, "canary and control both got worse" | Something else is broken, or the change damages a shared dependency | Look for an incident. If in doubt, `tg abort ID` |
| Version is **quarantined** | It was rolled back or aborted before | Publish a fixed version. To try the same bytes again, `tg release KEY DIGEST --reason ...` |
| Servers **lost** | No heartbeat for `--lost-after` | They keep their config. When they return they get whatever is right by then |
| The control plane is down | No rollout moves. Servers keep running, and changes on trial still undo themselves | Bring it back. Rollouts continue where they were |

## Security fix in a hurry

`tg publish KEY FILE --emergency "CVE-..., blocks exploit"`, and somebody with the approver role runs `tg approve ID`. It goes to one server per stratum, waits 30 seconds, then everywhere. Guards, health probes and local undo stay on.

## On a server

```
/var/lib/tidegate/prod/edge~bot-features/
  current -> versions/<digest>   what the application reads
  lkg     -> versions/<digest>   last version that passed its trial
  state.json                     has a "trial" entry while current is not confirmed
```

`ls -l` shows the state, and `cat current` shows the config, even when nothing else works.

## Roles

| Role | May |
|---|---|
| viewer | read |
| publisher | also publish, pause and abort |
| approver | also approve, resume, unfreeze, release, and change key definitions |

Tokens are random, at least 16 characters, and stored as SHA-256. `TIDEGATE_TOKENS=name:role:token,...` adds them at start.

`tidegated --demo file.json` (or `TIDEGATE_DEMO`) puts one-click accounts and scenarios on the dashboard. It hands the tokens in that file to anyone who can open the page, so never set it in production.
