Feature: Every run leaves a record
  What an automatic run did must be readable afterwards from what it left
  behind, not guessed from the state of the index. Today the record is the last
  run of each repository in auto.json, shown by status and doctor.

  Background:
    Given an indexed project

  @S-record-01
  Scenario: A run records its outcome, times and summary
    When an automatic run indexes a change
    Then auto.json has the outcome "ok", a start and a finish time and a summary
    And the summary says how many files were indexed

  @S-record-02
  Scenario: A run in progress is recorded as running
    Given an automatic run that is still re-reading
    When auto.json is read meanwhile
    Then its outcome is "running" and it has a start time and no finish time

  @S-record-03
  Scenario: A run that gave way to a manual index run records that it was skipped and why
    Given a manual index run holds the index lock
    When an automatic run starts
    Then auto.json has the outcome "skipped"
    And its summary says a manual index run holds the lock

  @S-record-04
  Scenario: A run says what each of its stages did
    Given an embedder that answers and a summary model the server does not have
    When an automatic run finishes
    Then the summary lists the embedded chunks
    And the summary lists the summarize stage as skipped with its reason

  @S-record-05
  Scenario: The status and doctor show the last run
    Given a project where no automatic run has happened yet
    Then doctor says no automatic run is recorded yet
    When an automatic run has finished
    Then the status has the last run's outcome, summary and finish time
    And doctor says how long ago the last automatic run was and how it ended

  @S-record-06 @gap
  Scenario: The record keeps a history of runs
    Given three automatic runs
    When the status is read as JSON
    Then it lists three runs, each with its start, end, counts and stop reason

  @S-record-07 @gap
  Scenario: What an automatic run prints carries a time
    Given an automatic run that prints a note
    When its stderr is read
    Then every line starts with a timestamp

  @S-record-08 @gap
  Scenario: A run that is skipped leaves a record of why
    Given index.auto is "session"
    When an edit run is started
    Then auto.json says it was skipped, why and when

  @S-record-09 @gap
  Scenario: The record has the outcome of each stage
    Given an automatic run with a re-read, an embed stage and a summarize stage
    When auto.json is read
    Then it has one outcome per stage: ok, pending, skipped or failed, with its reason
