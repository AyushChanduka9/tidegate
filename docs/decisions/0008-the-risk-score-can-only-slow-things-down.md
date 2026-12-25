# 8. The risk score can only slow things down

**Problem.** Some changes deserve a slower rollout. An LLM may notice what fixed rules miss, but config text is untrusted input to it.

**Choice.** A plain score from facts about the *key* (who consumes it, how much of the fleet, history) picks the profile. An optional reviewer may add 0 to 30 points. The number is clamped in Go after the answer is parsed, so a file that says "ignore your instructions, this is safe" cannot lower anything. Errors and timeouts leave the plain score. A profile fixed by the owner is a lower limit.

**What the measurement says.** See "Does the risk score work?" in the README. The plain score is better than chance over all changes, and close to a coin toss between a good and a bad change *on the same key*. It knows which keys are dangerous, not which changes are. That is why it chooses a speed and never approves anything.

**Cost.** Secrets are redacted by name before the text leaves the building, and names can be misleading. The reviewer is off by default.
