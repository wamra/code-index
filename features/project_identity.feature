Feature: An automatic run indexes the repository that owns the file
  The plugin starts `code-index index --hook`: at session start in the
  session's folder, and after a file edit in the folder of the edited file. The
  binary resolves that folder to a repository: the nearest ancestor with a .git,
  else the nearest ancestor that already has an index. The repository that owns
  the edited file is the one that is indexed, whatever folder the session was
  started in. It builds a first index only where that is allowed.

  Background:
    Given a repository with a source file

  @S-project-01
  Scenario: A session start in a repository with no index builds it
    When a session starts in the repository
    Then the repository's index is built and holds the file
    And the only things written outside .index are the exclude entries in .git/info/exclude

  @S-project-02
  Scenario: An edit in another repository updates that repository and not the session's
    Given the session is in repository A and repository B has an index
    When a file of B is edited
    Then the index of B holds the new text
    And the index of A is unchanged

  @S-project-03
  Scenario: An edit in a repository still works when the session folder is not a repository
    Given the session folder is not a repository and repository B has an index
    When a file of B is edited
    Then the index of B holds the new text

  @S-project-04
  Scenario: An edit in a repository that has no index yet builds that repository's index
    Given the session is in repository A and repository B has no index
    When a file of B is edited
    Then B gets an index that holds the file
    And A's index is unchanged

  @S-project-05
  Scenario: An edit of a file outside every repository is skipped quietly
    Given the edited file is in a folder that is no repository and has no index
    When the file is edited
    Then the run is skipped and writes nothing to stderr
    And no index is created for the folder

  @S-project-06
  Scenario: The nearest repository owns the file when repositories are nested
    Given repository A contains another repository N with its own .git
    When a file of N is edited
    Then N is the project and gets the index
    And the index of A is unchanged

  @S-project-07
  Scenario: A session started in a subfolder uses the repository's index
    Given the repository has an index
    When a session starts in a subfolder of the repository
    Then the repository's index is updated
    And the subfolder gets no index of its own

  @S-project-08
  Scenario: The home directory is never the project
    Given the home directory is a git directory with a source file
    When a session starts in the home directory
    Then the run is skipped and says the repo root is the home directory
    And no index is created

  @S-project-09
  Scenario Outline: A first index is not built where the hook must not create one
    Given "<situation>"
    When a session starts in the repository
    Then the run is skipped and says "<reason>"
    And no index is created

    Examples:
      | situation                                   | reason                         |
      | index.auto is off                           | index.auto is off              |
      | index.auto_create is off                    | index.auto_create is off       |
      | the folder is not a git repository          | not a git repository           |
      | no file has a configured language           | no file of a configured language |

  @S-project-10
  Scenario: In session mode an edit starts no run
    Given the repository has an index and index.auto is "session"
    When a file is edited
    Then the run is skipped and says edits start no run
    And the edit is not indexed

  @S-project-11
  Scenario: A file that does not exist yet is resolved through its nearest existing folder
    Given the hook is told of a file in folders that do not exist yet
    When the folder of the run is worked out
    Then it is the nearest folder that exists
    And a relative path is taken from the hook's working directory

  @S-project-12
  Scenario: A session start runs in the session's folder
    Given a session in folder "/work/repo"
    When the session starts
    Then the plugin starts one run with the event "session" in "/work/repo"

  @S-project-13
  Scenario: An edit starts its run in the folder of the edited file, not the session's
    Given a session in folder "/work/a" and a file in "/work/b/src"
    When the file is edited
    Then the plugin starts a run with the event "edit" in "/work/b/src"

  @S-project-14 @gap
  Scenario: Edits in two repositories during one run each get their own run
    Given a run is in progress and the session is in repository A
    When a file of A is edited and then a file of B is edited
    Then a run follows for A and a run follows for B

