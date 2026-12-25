Feature: The model is checked before a run uses it, and loaded only when needed
  Every provider has a driver that reports the state of its model: ready,
  cold (installed, not loaded), missing (the server does not have it) or down
  (the server does not answer). A stage sends no text while the model is
  missing or down: its items stay pending, none is marked failed, and the stage
  says why once. A cold model is loaded by a warm-up request according to the
  mode: auto loads only a cold model, on always asks the driver, off never
  loads. Hosted providers and Bedrock are never warmed and the check never
  bills. The built-in default embedder keeps its own quiet probe.

  Background:
    Given a model server and a model name

  @S-ready-01
  Scenario Outline: Ollama reports the state of its model
    Given an Ollama server where "<situation>"
    When the driver is asked whether the model is ready
    Then the state is "<state>"
    And no request that sends text to the model is made

    Examples:
      | situation                             | state   |
      | the model is installed and loaded     | ready   |
      | the model is installed, not loaded    | cold    |
      | another model is loaded               | cold    |
      | the model is not installed            | missing |
      | the loaded list cannot be read        | ready   |
      | the model list answers 500            | down    |

  @S-ready-02
  Scenario Outline: LM Studio reports the state of its model
    Given an LM Studio server where "<situation>"
    When the driver is asked whether the model is ready
    Then the state is "<state>"
    And no request that sends text to the model is made

    Examples:
      | situation               | state   |
      | the model is loaded     | ready   |
      | the model is not loaded | cold    |
      | the model is absent     | missing |

  @S-ready-03
  Scenario Outline: A server without LM Studio's model list is assumed ready and nothing is loaded
    Given an OpenAI-compatible server where "<situation>"
    When the driver is asked whether the model is ready and is warmed
    Then the state is "ready"
    And no load request is sent

    Examples:
      | situation                              |
      | the LM Studio list path is not found   |
      | the LM Studio list path is not allowed |
      | the LM Studio list is not JSON         |
      | the list entries say nothing of loading |

  @S-ready-04
  Scenario: LM Studio loads a cold model on request
    Given an LM Studio server with the model installed and not loaded
    When the driver is warmed
    Then one load request names the model
    And no request that sends text to the model is made

  @S-ready-05
  Scenario Outline: A hosted OpenAI-compatible server is never warmed and never billed by the check
    Given a hosted server whose model listing answers "<status>"
    When the driver is asked whether the model is ready and is warmed
    Then the state is "ready"
    And no request other than the model listing is sent

    Examples:
      | status |
      | 200    |
      | 401    |
      | 403    |

  @S-ready-06
  Scenario Outline: Anthropic is ready unless the service is down, and is never warmed
    Given an Anthropic server whose model listing answers "<status>"
    When the driver is asked whether the model is ready and is warmed
    Then the state is "<state>"
    And no request other than the model listing is sent

    Examples:
      | status | state |
      | 200    | ready |
      | 401    | ready |
      | 500    | down  |
      | 529    | down  |

  @S-ready-07
  Scenario: Bedrock is always ready and the check makes no call
    Given a Bedrock embedder and a Bedrock summarizer
    When each is asked whether its model is ready and is warmed
    Then the state is "ready"
    And no model call is made

  @S-ready-08
  Scenario Outline: The warm-up mode decides whether the driver is asked to load
    Given a model that is "<state>"
    When the model is prepared in mode "<mode>"
    Then the driver is asked to load <loads> time(s)
    And the result is "<result>"

    Examples:
      | state   | mode | loads | result  |
      | ready   | auto | 0     | ready   |
      | ready   | on   | 1     | ready   |
      | ready   | off  | 0     | ready   |
      | cold    | auto | 1     | ready   |
      | cold    | on   | 1     | ready   |
      | cold    | off  | 0     | cold    |
      | missing | on   | 0     | missing |
      | down    | on   | 0     | down    |

  @S-ready-09
  Scenario: A load that takes longer than the warm-up limit gives up and says so
    Given a cold model whose load never finishes
    When the model is prepared with a limit of a fraction of a second
    Then the result is a load that did not finish in time, with the model named
    And it returns within a small multiple of the limit

  @S-ready-10
  Scenario: A failed check is remembered for the process, so the stage does not repeat it
    Given a model that is missing
    When the model is checked twice in the same process
    Then the second answer is the first one
    And the server was asked once

  @S-ready-11
  Scenario: The embedding stage with a missing model sends no text and says so once
    Given an embedder whose server is up and does not have the model
    When an automatic run embeds
    Then no text is sent to be embedded
    And the run's summary says once that the model is not installed and how many chunks stay pending
    And the chunks are still waiting for a vector

  @S-ready-12
  Scenario: The embedding stage with a server that is down says so once and stays pending
    Given an embedder whose server does not answer
    When an automatic run embeds
    Then the run's summary says once that there was no answer from the server
    And no chunk is marked failed

  @S-ready-13
  Scenario: The summarize stage with a missing model sends nothing and exits with an error
    Given a summary model the server does not have
    When the summarize step runs
    Then it exits 1 and says once that the model is not installed and the items stay pending
    And no request is sent and no summary row is written

  @S-ready-14
  Scenario: A server that is down is told apart from a model that is not installed
    Given a summary model whose server does not answer
    When the summarize step runs
    Then it exits 1 and says the server is unreachable
    And it does not say the model is not installed
    And no summary row is written

  @S-ready-15
  Scenario Outline: The summarize stage warms by mode before its first summary
    Given a summary model that is "<state>" and warm-up mode "<mode>"
    When the summarize step runs for one item
    Then the model is warmed <warms> time(s)
    And the item is summarized

    Examples:
      | state  | mode | warms |
      | cold   | auto | 1     |
      | loaded | auto | 0     |
      | loaded | on   | 1     |
      | cold   | off  | 0     |

  @S-ready-16
  Scenario: A cold model is warmed once, before the first summary
    Given a cold summary model in mode auto
    When the summarize step runs for three items
    Then exactly one warm-up request is sent before the first summary
    And the next run in the same process asks nothing

  @S-ready-17
  Scenario: A load that does not finish leaves the items pending and says so once
    Given a summary model whose load does not finish within warmup.timeout_s
    When the summarize stage reports it
    Then it says the model did not finish loading and names warmup.timeout_s
    And the items stay pending

  @S-ready-18
  Scenario: Summarizing that waits for embedding loads nothing
    Given chunks that wait for embedding and a cold summary model
    When the summarize step runs
    Then the summary model is not touched

  @S-ready-19
  Scenario: The built-in default embedder stays silent and is not asked what is loaded
    Given the default embedder and a server that has the model
    And a server that lacks it
    When an automatic run embeds
    Then it prints nothing about embeddings
    And the server is not asked what is loaded
    And nothing is sent to the server that lacks the model

  @S-ready-20
  Scenario: The default embedder's probe result is remembered for ten minutes after an edit
    Given an earlier run that found no server a moment ago
    When an edit run starts
    Then the server is not asked again
    But a session-start run always asks
    And an answer older than ten minutes is not trusted
    And the memory is kept in auto.json as "embed_probe" and "embed_probe_ms"

  @S-ready-21
  Scenario: A repo's own file cannot choose the warm-up and the note says so
    Given an untrusted repo file with a warmup section
    When the configuration is loaded
    Then the warmup section is dropped
    And a note says a repo file cannot make automatic runs load models unless trusted

  @S-ready-22
  Scenario Outline: The warm-up setting comes from the config key, then the plugin option, then the default
    Given the config file "<file>" and the plugin options mode "<mode>" and limit "<limit>"
    When the settings are read
    Then warmup.mode is "<result_mode>" and warmup.timeout_s is <result_limit>

    Examples:
      | file                                     | mode  | limit | result_mode | result_limit |
      | {}                                       |       |       | auto        | 120          |
      | {}                                       | on    | 30    | on          | 30           |
      | {"warmup":{"mode":"off","timeout_s":45}} | on    | 30    | off         | 45           |
      | {"warmup":{"mode":"off"}}                | on    | 30    | off         | 30           |
      | {}                                       | maybe | 5     | auto        | 120          |

