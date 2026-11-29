package main

import (
	"crypto/sha256"
	"encoding/hex"

	codeindex "github.com/wamra/code-index"
)

// knownSkillSHA256 are the SHA-256 digests of every version of the code-search
// skill this project has shipped (skills/code-search/SKILL.md up to the plugin,
// then plugins/code-index/skills/code-search/SKILL.md), oldest first, the
// current one last. A standalone SKILL.md that is byte-identical to one of them
// was written by `install-skill` and has not been edited, so `setup` may replace
// or remove it; anything else is the user's. Whoever changes the shipped skill
// appends the new digest (TestKnownSkillsIncludeTheShippedOne fails until then).
var knownSkillSHA256 = []string{
	"b1dcf44e6c35b5a0e005e6bb824b95f92aa26dd20db8cdcebd80ea54ddda1499",
	"4276207609e3034104b0fb33b2a411c69a5f1f87050f661988e7cbeb9f7a406c",
	"912553f58ecbe16bc27a627b9a75638c59e0ba7aa1c511b7610fdd42c9a852a5",
	"9b6ccb2f6e1e2a81fdbf0fc2c77d565ef6b9f0a4fe03f402c1eae85e38058698",
	"fdce5ec3cf5f2cf3c568dae1fae5240f3381c2fdb685c1efcc89168511f794a5",
	"9ea8b3dff9d5511d47ba3161a9c1833c6dc33a5eb4a68a0d0b6bcef12a1988bd",
	"40987c6593331e25476df129d18d4c4e06e9d37ef3932a23163f597d9a02be72",
	"0c4746dbf6c0c1726d60a335a2ad826188d407dc8d06d4f05b28fdd3a47e7f67",
	"0f501070967387e112573d835eb32e0e7dd8e042365c43d73d34570c4bd12677",
	"49972ba259cc067bf3be0b8ac9e2192b777f9accc279f668da2d011e5edd007d",
	"5760da3f396fa5bf89eeb90e8256e21ba9eaa695d5483b15287ff49e7f7a11a2",
	"0a6221c0d1d77b95171b1a018e641731a45d858f2d05063cb759a97e329c6bdd",
	"14a153d203b0390ba2d31cf86ce7561173b77f32535386f905fa5f9ed8cd2ada",
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// skillIsOurs reports whether body is, byte for byte, a version of the skill
// this binary knows: the embedded one or a listed earlier one.
func skillIsOurs(body []byte) bool {
	sum := sha256Hex(body)
	if cur, err := codeindex.Mod.ReadFile(codeindex.SkillPath); err == nil && sha256Hex(cur) == sum {
		return true
	}
	for _, k := range knownSkillSHA256 {
		if k == sum {
			return true
		}
	}
	return false
}
