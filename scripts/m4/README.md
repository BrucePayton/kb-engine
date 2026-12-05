# Isolated Feishu Wiki acceptance

These gates exercise KB-Engine code against an independent synthetic Feishu HTTP server. They generate 640 distinct docx documents, paginated in 50-node pages, each with a verifiable Markdown body. The fixture accepts only dummy credentials, binds only to loopback, and rejects unknown routes. No Feishu account is required.

Run from a checkout with the pinned Go version and modules in the local cache:

```sh
scripts/m4/run.sh
scripts/m4/run_queue.sh
```

The first gate interrupts ingestion before document 126. It constructs a fresh connector from a cursor serialized on disk, verifies 515 further documents without duplicate writes and checks a subsequent incremental pass emits nothing.

The second gate needs Docker with `postgres:15-alpine` and `redis:7-alpine`. It creates disposable containers on a separate network, publishes random loopback ports, applies the real PostgreSQL listing checkpoint migration, and runs `ManualSyncWithOptions` and `ProcessSync` through real Redis/Asynq workers. The fake returns HTTP 400 once on listing page 3. The test checks the job is marked failed with two saved pages, then lets Asynq redeliver the same job. It verifies the first two pages were not rerequested and terminal success clears saved pages. A 125-document capped task followed by two uncapped tasks must persist `success` counts of 125, 515 and 0. It checks all 640 document bodies and the final source cursor. The knowledge ingestion sink, KB identity and tenant services are test doubles. No production parser, model, object store, frontend, platform login or complete server container is exercised by these gates.

The scripts remove their temporary containers, network and fixture processes on exit. To run only the synthetic fixture manually: `python3 scripts/m4/fake_feishu.py` (prints its ephemeral loopback URL).
