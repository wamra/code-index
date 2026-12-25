Feature: Every item ends as done, pending, skipped or failed, and the numbers say which
  An item is a summary, a chunk waiting for a vector, or a call to a model.
  What was not done on purpose is skipped, what waits for a later run is
  pending, and only what went wrong is failed, with its reason. A run that
  ended a call itself (the time limit, a server that is down, a model that is
  missing) did not fail that call. The status report and the model metrics show
  the same numbers the index stores.

  Background:
    Given an indexed project

  @S-outcome-01
  Scenario: A summary the model wrote is stored as ok
    Given a model that answers
    When the item is summarized
    Then its summary has status "ok" and no failure reason
    And no attempt is counted against it

  @S-outcome-02
  Scenario: An item the model rejects is failed with its reason and one attempt
    Given a model that rejects the item with the reason "bad response"
    When the item is summarized
    Then its summary has status "failed" and the reason "bad response"
    And one attempt is counted against it

  @S-outcome-03
  Scenario: An item whose call timed out stays pending and uses no attempt
    Given a model whose answer times out
    When the item is summarized
    Then the item has no summary row and is still pending
    And no item is marked failed

  @S-outcome-04
  Scenario: A server that is down marks nothing
    Given a model server that is down
    When the summarize step runs
    Then it stops with the server named as down
    And no summary row is written

  @S-outcome-05
  Scenario: An embedding run cut by its time limit leaves its chunks pending, none failed
    Given an embedder that answers more slowly than the limit
    When the embedding step runs under that limit
    Then the step stops with the limit as its reason
    And every chunk is still waiting for a vector
    And no chunk is marked failed

  @S-outcome-06
  Scenario: An embedder that is down leaves its chunks pending, none failed
    Given an embedder that is down
    When the embedding step runs
    Then the step stops with the embedder named as down
    And every chunk is still waiting for a vector
    And no chunk is marked failed

  @S-outcome-07
  Scenario: A chunk the embedder refuses is the only one marked failed
    Given an embedder that refuses one chunk and embeds the others
    When the embedding step runs
    Then that chunk is marked failed
    And every other chunk has a vector

  @S-outcome-08 @gap
  Scenario: The embed metrics count a batch cut by the time limit as cut, not as failed
    Given an embedder that answers more slowly than the limit
    When the embedding step runs under that limit
    Then the "failed" counter of the "embed" stage in the metrics is 0

  @S-outcome-09 @gap
  Scenario: The embed metrics count a batch sent to a server that is down as down, not as failed
    Given an embedder that is down
    When the embedding step runs
    Then the "failed" counter of the "embed" stage in the metrics is 0

  @S-outcome-10
  Scenario: The embed metrics count the chunks the embedder refused
    Given an embedder that refuses one chunk and embeds the others
    When the embedding step runs
    Then the "failed" counter of the "embed" stage in the metrics is 1

  @S-outcome-11
  Scenario: The summarize metrics count an item the model rejected
    Given a model that rejects one item and answers the others
    When the summarize step runs
    Then the "failed" counter of the "summarize" stage in the metrics is 1

  @S-outcome-12 @gap
  Scenario: The summarize metrics do not count a call that the time limit cancelled
    Given a model that answers more slowly than the limit
    When the summarize step runs under that limit
    Then the "failed" counter of the "summarize" stage in the metrics is 0
    And the item is still pending

  @S-outcome-13
  Scenario: The status counts equal what the index stores
    Given an index with embedded chunks, pending chunks and summaries done and pending
    When the status is read as JSON
    Then the embedded and summarized stages report the done and pending counts the database holds
    And the attention list advises "code-index index --embed" and "code-index summarize"

  @S-outcome-14
  Scenario: A summarize step that was skipped on purpose does not turn the run into a failure
    Given chunks that wait for embedding and a run that summarizes
    When the automatic run finishes
    Then its outcome is "ok"
    And its summary says the summarize step was skipped and why
    And no summary row is written

  @S-outcome-15 @gap
  Scenario: A run that paused at its limit is shown as paused, not as an error
    Given an automatic run that stopped at its time limit with work pending
    When the status is read as JSON
    Then the last run says it paused and that the next run continues
    And no attention item says the run "ended: deadline" and advises the doctor
