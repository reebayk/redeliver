# Deterministic Fault Injection (T4.3)

`engine/internal/plan` generates reproducible, JSON-serializable fault plans from a seed, an event list, and a fault `Profile`. Plan generation is strictly separate from fault execution.

## Determinism Guarantee

- Uses a local `math/rand/v2` PCG generator (`rand.New(rand.NewPCG(uint64(seed), planPCGStream))`).
- Never calls global randomness functions.
- Given the same `events`, `Profile`, and `seed`, `plan.Generate` always produces byte-identical JSON output via `(*Plan).MarshalJSONPretty()`.

## Profile Configuration Example

Example YAML representation matching `plan.Profile` tags (for use when `T4.4` wires profiles into `redeliver.yaml` / CLI):

```yaml
max_attempts: 5
min_faults: 1
max_faults: 6
max_delay_ms: 400
max_duplicate_copies: 2
allow_duplicate: true
allow_concurrent: true
allow_delay: true
allow_reorder: true
allow_drop_request: true
allow_drop_response: true
```

> Note: `examples/redeliver.yaml` and `engine/internal/config` strict YAML parsing are intentionally unchanged in T4.3.

## Supported Fault Types

| Type | Fields | Semantics |
|---|---|---|
| `duplicate` | `event_id`, `copies`, `concurrent`, `concurrent_group` | Sends `copies` extra deliveries of `event_id`. When `concurrent: true`, the base delivery and its extra copies share a unique deterministic `concurrent_group` (e.g. `cg_1`) so an executor dispatches them together (at most one concurrent duplicate fault per event). When `concurrent: false`, copies are sequential with no group. |
| `delay` | `event_id`, `delay_ms` | Delays delivery of `event_id` by `delay_ms` milliseconds (`1..max_delay_ms`), causing out-of-order arrival. `max_delay_ms` limits each **individual** `delay` fault, not the accumulated delay; multiple delays on the same event sum in the derived schedule. Attaches only to base deliveries (`copy_index: 0`), not duplicate copies. |
| `reorder` | `event_id`, `swap_with` | Swaps the base positions of two distinct events (`event_id` and `swap_with`) in plan order. Requires at least two events. |
| `drop_request` | `event_id`, `attempt` | Drops the provider request on 1-based `attempt` before the store receives it. Attaches only to base deliveries (`copy_index: 0`), not duplicate copies. Never targets the final attempt (`attempt < max_attempts`). |
| `drop_response` | `event_id`, `attempt` | Lets the store process the request on 1-based `attempt`, then drops the response so the provider retries. Attaches only to base deliveries (`copy_index: 0`), not duplicate copies. Never targets the final attempt (`attempt < max_attempts`). |

## Safety Invariants Enforced by `Validate()`

- `max_attempts >= 1` (`>= 2` when `allow_drop_request` or `allow_drop_response` is enabled).
- `plan.max_attempts` must equal `profile.max_attempts`.
- `min_faults <= max_faults` and generated fault count stays inside `[min_faults, max_faults]`.
- `allow_concurrent` requires `allow_duplicate: true`.
- Every `concurrent: true` duplicate sets a non-empty `concurrent_group`; non-concurrent duplicates must omit it.
- At most one `concurrent: true` duplicate fault is allowed per event, and `concurrent_group` IDs must be unique across faults.
- Every concurrent group in the derived schedule must contain a base delivery (`copy_index: 0`) and at least one duplicate copy (`copy_index >= 1`).
- No two drop faults may target the same `(event_id, attempt)` pair.
- Final attempt (`max_attempts`) never receives a drop fault, so a correct handler can always succeed on its last retry.
- Incompatible fields on any fault type (e.g. `delay_ms` on `duplicate`, or `swap_with == event_id`) are rejected.
- `plan.schedule` must match `BuildSchedule(plan.events, plan.faults)` exactly; missing, stale, reordered, or tampered schedules are rejected.

## Example Serialized Plan JSON

```json
{
  "seed": 42,
  "max_attempts": 5,
  "profile": {
    "max_attempts": 5,
    "min_faults": 1,
    "max_faults": 6,
    "max_delay_ms": 400,
    "max_duplicate_copies": 2,
    "allow_duplicate": true,
    "allow_concurrent": true,
    "allow_delay": true,
    "allow_reorder": true,
    "allow_drop_request": true,
    "allow_drop_response": true
  },
  "events": ["evt_1", "evt_2", "evt_3"],
  "faults": [
    {
      "id": "flt_1",
      "type": "duplicate",
      "event_id": "evt_1",
      "copies": 1,
      "concurrent": true,
      "concurrent_group": "cg_1"
    },
    {
      "id": "flt_2",
      "type": "drop_response",
      "event_id": "evt_2",
      "attempt": 1
    }
  ],
  "schedule": [
    { "order": 1, "event_id": "evt_1", "copy_index": 0, "concurrent_group": "cg_1" },
    { "order": 2, "event_id": "evt_1", "copy_index": 1, "concurrent_group": "cg_1" },
    {
      "order": 3,
      "event_id": "evt_2",
      "copy_index": 0,
      "drops": [{ "attempt": 1, "type": "drop_response" }]
    },
    { "order": 4, "event_id": "evt_3", "copy_index": 0 }
  ]
}
```

## Scope Boundary

- **T4.3 (this package):** deterministic plan generation, validation, schedule derivation, and JSON serialization.
- **T4.4:** executing generated plans with the provider/sink, evaluating the three rule types (`at_most_once`, `exactly_once`, `final_state`), and returning exit code `0` / `1` / `2`.
- **T5.1:** crash injection (`before` / `after` effect via Docker Compose).
- **T5.2:** `ddmin` shrinking over `Plan.Faults` and replay from `failure.json`.
