# code-index

**Spend tokens on the problem, not on finding things.** Claude looks it up instead of rereading it.

| With the indexes | Tokens without | Tokens with | Saved |
|---|---|---|---|
| 🔎 **Find code** (definitions, callers, impact) | 66.6k | 4.6k | **93%** |
| 🧠 **Recall a past session** | 17.4M | 5.1M | **up to 71%** |

<sub>Estimated tokens. 31-question code benchmark; 558 queries on a real daily-use archive.</sub>

- 🎯 **Answers, not file dumps.** Definitions, callers, the impact of a change, and which types implement an interface.
- ⚡ **Zero setup.** Indexes and refreshes itself in the background.
- 🌍 **Any language.** Language servers or your own extractors.
- 🔒 **Private.** One file in your repo; nothing leaves your machine by default.

## Install

```
claude plugin marketplace add wamra/wammy-plugins
claude plugin install code-index@wammy-plugins
```

Restart Claude Code (v2.1.287 or later) and open a git repo. macOS, Linux and Windows.

[Full reference](docs/reference.md) · [Benchmark](bench/README.md) · [MIT](LICENSE)
