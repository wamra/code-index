package main

import (
	"os"
	"strings"

	"github.com/wamra/code-index/internal/config"
)

// oldStarterHintText is the one line `doctor` and `stats` print when the central
// config file is a starter that an older `config init` wrote.
const oldStarterHintText = "this config was written by an older `code-index config init` and pins embeddings off; run `code-index config upgrade` to review the change, or set embed.enabled to true"

// oldStarterHint returns oldStarterHintText when embeddings are off because the
// central config file pins them off (see config.OldStarter), and "" otherwise.
// Only the central file is checked, not repos entries or a repo's own file.
// CODE_INDEX_EMBED set to a value that switches embeddings on or off decides the
// state by itself: the file is then not the reason, and nothing is said.
func oldStarterHint() string {
	switch strings.ToLower(os.Getenv("CODE_INDEX_EMBED")) {
	case "0", "false", "off", "no", "1", "true", "on", "yes":
		return ""
	}
	if config.OldStarterFile(configPath()) {
		return oldStarterHintText
	}
	return ""
}
