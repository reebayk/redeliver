# Decisions

| # | Decision | Why | Trade-off |
|---|---|---|---|
| 1 | E-commerce store plus test engine | On the approved topic list; gives the tool a visible demo | Two things to build |
| 2 | Open-source tool, not SaaS | Fits the time; avoids hosting a service that could be abused to hit other sites | No revenue story |
| 3 | Engine in Go | Small static binary, good concurrency, matches the lightweight goal | Team may need to learn it. Fallback: TypeScript, decide before T4.1 |
| 4 | Store in Fastify + React | Common, well documented | Two languages in one repo |
| 5 | PostgreSQL | Real transactions and row locks | Heavier than SQLite |
| 6 | Fake payment provider | Free, fully controllable | Not proof against any specific real provider |
| 7 | Crash at side-effect boundaries | Precise and repeatable | Cannot crash at arbitrary points such as mid-commit |
| 8 | Effects go to a sink | Lets the engine see what the app did | Apps need a test adapter |
| 9 | Public repo from day one | Visible history for portfolio and authorship | Others can see it; secrets discipline is essential |
| 10 | Single EC2 instance | Cheap and simple | No high availability |
| 11 | Use strict `tsc --noEmit` instead of ESLint in T2.3 CI | Zero new dependencies; avoids unverified `typescript-eslint` compatibility with TypeScript 7.x | No style/lint rules until a linter is added later |
| 12 | Add `gopkg.in/yaml.v3` to the Go engine | Go stdlib has no YAML parser; needed for strict `redeliver.yaml` parsing with `KnownFields(true)` | One external dependency in `engine/go.mod` (zero transitive deps) |

## Prior art (be honest in the report)
Similar open-source tools exist, for example Hookstorm (https://github.com/vyktoremario/hookstorm) and Hookcheck (https://github.com/ljn-forge/hookcheck). Our focus is crash injection, failure shrinking and a visual timeline. Re-check them before claiming any of these as unique.
