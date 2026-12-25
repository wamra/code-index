Feature: An automatic run stops at its time limit without failing anything
  An automatic run has two time limits that do not borrow from each other.
  The re-read of changed files is bounded by index.auto_deadline_s (default 120
  seconds). The embed and summarize stages start after the re-read and are
  bounded by index.auto_model_s (default 600 seconds, or the plugin option "auto
  time limit" in minutes when no file sets it). When a limit is reached the run
  says which key, what finished is kept, what did not is pending and the next
  run continues. A model that has to be loaded first is loaded before that
  clock starts.

  Background:
    Given an indexed project with an automatic run that can be started

  @S-limit-01
  Scenario: The re-read stops at index.auto_deadline_s and says so
    Given index.auto_deadline_s is 1 and a language server that needs longer
    When the automatic run starts
    Then its outcome is "deadline"
    And its summary names "index.auto_deadline_s" and says the next run continues
    And the run does not take much longer than the limit

  @S-limit-02
  Scenario: The embedding stage stops at index.auto_model_s and the re-read is kept
    Given index.auto_model_s is 1 and an embedder that answers more slowly
    And a file was added
    When the automatic run starts
    Then its outcome is "deadline"
    And its summary names "index.auto_model_s" and not "index.auto_deadline_s"
    And its summary says embedding paused and how many chunks are pending
    And the added file is indexed

  @S-limit-03
  Scenario: The model stages are not bounded by the re-read limit
    Given index.auto_deadline_s is 1, index.auto_model_s is 60 and an embedder that takes longer than 1 second
    When the automatic run starts
    Then its outcome is "ok"
    And every chunk has a vector

  @S-limit-04
  Scenario: The summarize stage stops at index.auto_model_s and says it paused
    Given index.auto_summarize is on, index.auto_model_s is 2 and a model that is slow
    When the automatic run starts
    Then its outcome is "deadline"
    And its summary says summarize paused at the deadline and the next run continues

  @S-limit-05
  Scenario: A run cut at the limit marks nothing failed and uses no attempt
    Given index.auto_summarize is on, index.auto_model_s is 1 and a model that is slower than that
    When the automatic run starts
    Then no summary is marked failed
    And no item has an attempt counted against it

  @S-limit-06
  Scenario: The next run continues where the cut run ended
    Given an automatic run that was cut while embedding
    And the embedder is fast again
    When the next automatic run starts
    Then every chunk has a vector
    And its outcome is "ok"

  @S-limit-07
  Scenario Outline: The model-stage limit comes from the config key, then the plugin option, then the default
    Given the config file "<file>" and the plugin option "<minutes>" minutes
    When the settings are read
    Then index.auto_model_s is <model_s> and index.auto_deadline_s is <deadline_s>

    Examples:
      | file                          | minutes | model_s | deadline_s |
      | {}                            |         | 600     | 120        |
      | {}                            | 3       | 180     | 120        |
      | {}                            | 2.5     | 150     | 120        |
      | {"index":{"auto_model_s":45}} |         | 45      | 120        |
      | {"index":{"auto_model_s":45}} | 3       | 45      | 120        |
      | {"index":{"auto_deadline_s":30}} | 3    | 180     | 30         |

  @S-limit-08
  Scenario Outline: A plugin option that makes no sense is ignored
    Given the plugin option "<minutes>" minutes
    When the settings are read
    Then index.auto_model_s is 600

    Examples:
      | minutes |
      | abc     |
      | 0       |
      | 0.5     |
      | -5      |
      | 241     |
      | NaN     |
      | 10m     |

  @S-limit-09
  Scenario: The plugin passes its limit and warm-up options to the binary
    Given the plugin options "auto time limit" 3, "model warm-up" "on" and "warm-up time limit" 30
    When a run is started
    Then the binary gets them as CLAUDE_PLUGIN_OPTION_AUTO_TIME_LIMIT_MINUTES, CLAUDE_PLUGIN_OPTION_MODEL_WARMUP and CLAUDE_PLUGIN_OPTION_MODEL_WARMUP_TIMEOUT_SECONDS

  @S-limit-10
  Scenario: The model clock starts after a cold model has been loaded
    Given a cold summary model whose load takes longer than index.auto_model_s
    When the automatic run summarizes
    Then the load is not charged to the limit
    And the run's outcome is "ok"

  @S-limit-11 @gap
  Scenario: A batch already sent when the limit is reached is allowed to finish
    Given index.auto_model_s is 1 and an embedder whose one batch takes 2 seconds
    When the automatic run starts
    Then the batch is embedded and stored
    And nothing further is sent

  @S-limit-12 @gap
  Scenario: A summary already asked for when the limit is reached is allowed to finish
    Given index.auto_summarize is on, index.auto_model_s is 1 and a model that needs 2 seconds for one summary
    When the automatic run starts
    Then that summary is stored
    And nothing further is asked

  @S-limit-13 @gap
  Scenario: Loading the summary model is not charged to the limit when summarizing waits for embedding
    Given chunks that need embedding, a cold summary model whose load takes longer than index.auto_model_s
    When the automatic run embeds and then summarizes
    Then the load is not charged to the limit
    And the run's outcome is "ok"

  @S-limit-14 @gap
  Scenario: Every time limit the product applies is shown by the config command
    Given the product applies an embed probe memory of 10 minutes that no setting shows
    When config is run
    Then the output lists that limit with its value and where it comes from
