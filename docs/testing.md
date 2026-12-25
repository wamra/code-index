# Behaviour scenarios

`features/` holds the behaviour of the automatic run as plain Gherkin scenarios, one file per area:

| File | Area |
|---|---|
| `outcomes.feature` | an item ends as done, pending, skipped or failed, and the metrics and status say so |
| `time_limit.feature` | the run limit and the model limit, what stops at them, how the settings resolve |
| `model_readiness.feature` | model state per provider driver, the pre-check, the warm-up modes |
| `project_identity.feature` | which repository a hook run indexes |
| `follow_up.feature` | work after the text pass, and work that must not be left behind |
| `run_record.feature` | what a run leaves behind for the next reader |

There is no Gherkin runner. Each scenario has a tag `@S-<area>-<nn>` (`S-limit-06`) and is bound by that id to a test:

- Go: a subtest named `t.Run("S-limit-06 <title>", ...)` in the package that owns the behaviour (`bdd_*_test.go`). The steps are named after the Given, When and Then lines.
- TypeScript (plugin hooks): a test in `plugins/code-index/hooks/register.test.ts` whose name contains the id.

`@gap` marks a scenario for behaviour that is not built yet.

- A Go gap subtest calls `t.Skip("gap: ...")` as its first line, with the reason. The assertions under it are the acceptance test: delete the skip when the behaviour exists.
- The TypeScript runner has no skip. A gap test uses `stillAGap(reason, acceptance)`: it runs the acceptance assertions, passes and prints `(gap) reason` while they throw, and fails once they pass, which means the gap is closed and the tag and helper call must go.

`features/features_test.go` keeps the two sides together. It fails when an id is used twice, a scenario has no id, an id has no test, or a test names an id that no feature file has. It logs the `@gap` scenarios (`go test -v ./features`).

Scenarios use fakes for the model servers; none needs a real model.
