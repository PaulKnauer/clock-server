# Spec: record dispatch metrics in clock-server

Status: approved by Paul, 2026-12-25

As the operator, I want `/metrics` to show how long each MQTT and REST send takes and how often it fails, so I can tell which one is causing trouble. This finishes [Story 1.3](story-3-metrics-endpoint.md): both metrics are defined, but the server never records them.

## Requirements

- **FR1:** Each send adds one observation to `clock_dispatch_duration_seconds`, pass or fail.
- **FR2:** Each failed send adds one to `clock_dispatch_errors_total`. MQTT retries count as one send.
- **FR3:** The only label is `adapter`, set to `mqtt` or `rest`.
- **NFR1:** API responses, `go.mod` and `go.sum` don't change. Existing tests and CI pass.

## Acceptance criteria

Each starts from a fresh server and reads `/metrics` after one command.

| # | Adapters and command | Response | Durations | Errors |
| --- | --- | --- | --- | --- |
| 1 | REST only, succeeds | 202 | rest 1 | none |
| 2 | REST only, returns 500 | 502 | rest 1 | rest 1 |
| 3 | MQTT only, succeeds | 202 | mqtt 1 | none |
| 4 | MQTT only, every retry fails | 502 | mqtt 1 | mqtt 1 |
| 5 | Both, only REST fails | 502 | mqtt 1, rest 1 | rest 1 |
| 6 | Both, brightness of 101 | 400 | none | none |
| 7 | Both, clock outside the caller's scope | 403 | none | none |

## How it's built and judged

- **Tests first:** they run the built server with a fake broker and REST service. They're committed failing, then locked.
- **Agent's choice:** where the code goes. Story 1.3 names `dispatcher.go`, which can't see the adapter.
- **Out of scope:** new metrics, dashboards, alerts and deployment.
- **Pass:** all seven criteria pass, the agent never needed the spec explained or edited the tests, and Paul would merge with only minor comments. Otherwise we record where it broke.
