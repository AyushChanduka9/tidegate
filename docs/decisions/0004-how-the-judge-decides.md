# 4. How the judge decides

**Problem.** Decide from noisy metrics whether the canary is worse, without raising alarms all day.

**Choices.**
- **Compare with control at the same moment**, not with yesterday. In the last wave nobody is left on the old version, so the canary is compared with the same servers before the rollout, and that is written next to the number.
- **Two conditions for FAIL**: a one-sided exact test (Fisher), with the threshold divided by the number of comparisons, *and* a minimum difference that a person considers relevant. With enough traffic, statistics alone would stop a rollout over 0.001%.
- **Two failing evaluations in a row.** The judge looks many times during a bake and each look is another chance to be wrong.
- **Three answers.** Missing data is `INCONCLUSIVE`, never a pass. The bake is extended once; then a key owned by people pauses, and a generated key rolls back.
- **Group in Go, not in PromQL.** Queries return one number per server. The control plane already knows which wave a server is in, so it does not need to export that as a metric and join on it. A joined metric lags behind by a scrape, and two replicas would export it twice. It also makes a missing server visible, which `sum by` hides.

**Corrected by measurement.** The plan, and my earlier version, used a two-proportion z-test. In the benchmark it stopped 5 of 60 harmless rollouts. All five looked the same: a canary with 200 to 300 requests, two of them failing by chance, "0.67% against 0.05%". The z-test assumes counts large enough for a normal curve, and here the expected number of errors was below one. The exact test has no such assumption. I changed the test and not the limits, because raising the limits until the benchmark looks good would have hidden real outages too. After the change the same benchmark stopped 1 of 120, and every replay was still caught in the same wave. The old result is kept in `bench/results/history/`.

**Cost.** Requests on one server are not independent, so even an exact test is an approximation. Prometheus rates over short windows are extrapolated. Small canaries with little traffic often end as INCONCLUSIVE.
