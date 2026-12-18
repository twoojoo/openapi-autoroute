# Contributing

Issues and pull requests are welcome. For anything large, open an issue first.

- `make test` must pass. Run `make e2e` (needs Docker, kubectl, helm and curl) when you touch the
  cluster code, the chart or the generated routes.
- Keep `internal/spec`, `internal/expose`, `internal/route` and `internal/state` free of network
  access and clocks, apart from the document download.
- When in doubt, do not publish: a change that can make a private path reachable needs a test in
  `internal/expose`.
- Do not paste real API documents of your company in issues: reduce them to a made-up example.
