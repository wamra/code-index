Feature: Follow-up work gets done and nothing is left behind
  After the re-read, the same automatic run embeds the chunks and then writes
  summaries. Work a run could not finish (cut at its limit, model not ready)
  stays pending and is picked up by the next run. Edits come in bursts: one run
  at a time per repository, and the last edits of a burst are never lost.

  Background:
    Given an indexed project with an automatic run

  @S-followup-01
  Scenario: Embedding follows the re-read in the same run
    Given an embedder that answers
    When a file is added and the automatic run starts
    Then the new file is indexed
    And every chunk has a vector
    And the summary says how many chunks were embedded

  @S-followup-02
  Scenario: Summarizing follows embedding in the same run
    Given an embedder and a summary model that answer, with auto_embed and auto_summarize on
    When the automatic run starts
    Then every chunk has a vector
    And the summary model was asked
    And summaries are stored

  @S-followup-03 @gap
  Scenario: The summaries a run wrote are embedded by that same run
    Given summaries are embedded (embed.summaries), an embedder and a summary model that answer
    When the automatic run starts
    Then every finished summary has a vector when the run ends

  @S-followup-04
  Scenario: Summaries left without a vector are embedded by the next run
    Given finished summaries that have no vector
    When the next automatic run starts
    Then every finished summary has a vector

  @S-followup-05
  Scenario: Summarizing waits while chunks wait for embedding, and says so
    Given a configured embedder that has not embedded yet and auto_summarize on
    When the automatic run starts with the embedder not used
    Then the summary model is not asked
    And the run's summary says summarize was skipped because chunks wait for embedding

  @S-followup-06
  Scenario: Only one automatic run works at a time
    Given an automatic run that is working
    When a second call arrives from another process
    Then it returns at once and says another automatic run is in progress
    And the first run indexes the change

  @S-followup-07
  Scenario: A burst of edits starts one run now and one trailing run for the rest
    Given a session with automatic runs
    When four files are edited one after another
    Then the plugin starts one edit run at once
    And one trailing edit run after the gap

  @S-followup-08
  Scenario: An edit that arrives while a run is working is not lost
    Given an edit run that is still working
    When another file is edited
    Then no second run starts yet
    And one more run starts after the first ends

  @S-followup-09
  Scenario: Files changed while no session was open are picked up at the next session start
    Given files were added, changed and deleted while no automatic run was active
    When a session starts
    Then the added and changed files are indexed
    And the deleted file is gone from the index
    And the status reports no file changed on disk

  @S-followup-10
  Scenario: Embedding left pending by a cut run is continued by the next run without an edit
    Given an automatic run that was cut while embedding
    When the next session starts
    Then the remaining chunks are embedded

  @S-followup-11
  Scenario: Summaries left pending by a cut run are continued by the next run without an edit
    Given an automatic run that was cut while summarizing
    When the next session starts
    Then the remaining items are summarized

  @S-followup-12 @gap
  Scenario: A run that was cut starts its own continuation
    Given an automatic run that ended with "deadline" and work pending
    When nothing is edited and no session starts
    Then a further run is arranged for that repository
