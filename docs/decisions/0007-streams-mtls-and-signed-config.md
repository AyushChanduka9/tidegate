# 7. Streams, mTLS and signed config

**Problem.** Thousands of servers need changes within a second, and a server must not accept config from the wrong place.

**Transport.** Polling every 30 s is simple and slow; every second it is load without news. I chose one long stream per agent (ConnectRPC over HTTP/2). An assignment carries the *desired state* and a generation number, so a lost or repeated message is harmless, and after a reconnect the server just says again what it wants.

**Identity.** mTLS. The certificate contains `tidegate://<env>/<instance>`, and the server takes the identity from there, never from the message. An agent can only download content of keys whose selector matches it, and a certificate from another environment cannot take over a server with the same name. (Writing the tests for this note showed that neither was true at the time.)

**Integrity.** Digest and signature are separate. The digest proves the bytes are complete. The Ed25519 signature covers environment, key *and* digest, so a correct staging file cannot be replayed as production config, even by somebody who can write to the bucket.

**Reconnects.** Every client waits a random time between zero and a growing limit, and the server admits a fixed number of new streams per second. The README has the measurement.

**Cost.** Certificates have to be issued and renewed. This project issues them from a development CA and has no enrolment service.
