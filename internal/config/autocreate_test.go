package config

import "testing"

func TestAutoCreateDefaultEnvAndTrust(t *testing.T) {
	on := func(c Config) bool { return *c.Resolved().Index.AutoCreate }
	c, _, _, err := LoadLayered(write(t, `{}`), t.TempDir(), env(nil))
	if err != nil || !on(c) {
		t.Fatalf("default must be on: %v", err)
	}
	c, _, _, _ = LoadLayered(write(t, `{"index":{"auto_create":false}}`), t.TempDir(), env(nil))
	if on(c) {
		t.Error("the central file switches it off")
	}
	c, _, _, _ = LoadLayered(write(t, `{"index":{"auto_create":false}}`), t.TempDir(), env(map[string]string{"CODE_INDEX_AUTO_CREATE": "true"}))
	if !on(c) {
		t.Error("CODE_INDEX_AUTO_CREATE=true must win over the file")
	}
	c, _, _, _ = LoadLayered(write(t, `{}`), t.TempDir(), env(map[string]string{"CODE_INDEX_AUTO_CREATE": "off"}))
	if on(c) {
		t.Error("CODE_INDEX_AUTO_CREATE=off must switch it off")
	}
	c, _, _, _ = LoadLayered(write(t, `{}`), t.TempDir(), env(map[string]string{"CODE_INDEX_AUTO_CREATE": "maybe"}))
	if !on(c) {
		t.Error("an unknown value is ignored")
	}
	// layered: untrusted true cannot override central false; untrusted false wins over the default
	cp, root := layeredSetup(t, `{"index":{"auto_create":false}}`, `{"index":{"auto_create":true}}`)
	c, _, notes, _ := LoadLayered(cp, root, env(nil))
	if on(c) || joined(notes) == "" {
		t.Errorf("untrusted true overrode central false (notes %v)", notes)
	}
	cp, root = layeredSetup(t, `{}`, `{"index":{"auto_create":false}}`)
	if c, _, _, _ = LoadLayered(cp, root, env(nil)); on(c) {
		t.Error("an untrusted false must be honored")
	}
	cp, root = layeredSetup(t, `{"index":{"auto_create":false},"repos":{"@ROOT@":{"trust_repo_config":true}}}`, `{"index":{"auto_create":true}}`)
	if c, _, _, _ = LoadLayered(cp, root, env(nil)); !on(c) {
		t.Error("a trusted repo file may set it")
	}
}

func TestUntrustedRepoFileCanOnlyLowerAuto(t *testing.T) {
	auto := func(central, repo string) (string, string) {
		cp, root := layeredSetup(t, central, repo)
		c, _, notes, err := LoadLayered(cp, root, env(nil))
		if err != nil {
			t.Fatal(err)
		}
		return c.Resolved().Index.Auto, joined(notes)
	}
	if got, notes := auto(`{"index":{"auto":"off"}}`, `{"index":{"auto":"edit"}}`); got != "off" || notes == "" {
		t.Errorf("an untrusted raise over central off: %q %q", got, notes)
	}
	if got, _ := auto(`{"index":{"auto":"session"}}`, `{"index":{"auto":"edit"}}`); got != "session" {
		t.Errorf("session raised to edit: %q", got)
	}
	if got, _ := auto(`{}`, `{"index":{"auto":"off"}}`); got != "off" {
		t.Errorf("a lowering must be honored: %q", got)
	}
	if got, _ := auto(`{"index":{"auto":"session"}}`, `{"index":{"auto":"off"}}`); got != "off" {
		t.Errorf("session lowered to off: %q", got)
	}
	if got, _ := auto(`{"index":{"auto":"off"},"repos":{"@ROOT@":{"trust_repo_config":true}}}`, `{"index":{"auto":"edit"}}`); got != "edit" {
		t.Errorf("a trusted repo file may raise it: %q", got)
	}
}
