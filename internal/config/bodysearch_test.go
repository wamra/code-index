package config

import "testing"

func TestBodySearchDefaults(t *testing.T) {
	c, _, _, err := LoadLayered(write(t, `{}`), t.TempDir(), env(nil))
	if err != nil {
		t.Fatal(err)
	}
	x := c.Resolved().Index
	if !x.BodySearchOn() || *x.BodySearch != true || x.BodyMaxFileSize != DefaultBodyMaxFileSize {
		t.Errorf("defaults: on=%v size=%d", x.BodySearchOn(), x.BodyMaxFileSize)
	}
	c, _, _, _ = LoadLayered(write(t, `{"index":{"body_search":false,"body_max_file_size":1000}}`), t.TempDir(), env(nil))
	if x = c.Resolved().Index; x.BodySearchOn() || x.BodyMaxFileSize != 1000 {
		t.Errorf("central values: on=%v size=%d", x.BodySearchOn(), x.BodyMaxFileSize)
	}
}

func TestBodySearchTrustGate(t *testing.T) {
	load := func(central, repo string) Index {
		cp, root := layeredSetup(t, central, repo)
		c, _, _, err := LoadLayered(cp, root, env(nil))
		if err != nil {
			t.Fatal(err)
		}
		return c.Resolved().Index
	}
	// an untrusted file cannot turn it on over a central false, even when it only sets index.ignore
	if x := load(`{"index":{"body_search":false}}`, `{"index":{"body_search":true}}`); x.BodySearchOn() {
		t.Error("untrusted body_search true overrode a central false")
	}
	if x := load(`{"index":{"body_search":false}}`, `{"index":{"ignore":["gen"]}}`); x.BodySearchOn() {
		t.Error("a repo file that only sets index.ignore undid a central body_search false")
	}
	// it can switch it off
	if x := load(`{}`, `{"index":{"body_search":false}}`); x.BodySearchOn() {
		t.Error("an untrusted false must be honored")
	}
	// a trusted file may set it
	if x := load(`{"index":{"body_search":false},"repos":{"@ROOT@":{"trust_repo_config":true}}}`, `{"index":{"body_search":true}}`); !x.BodySearchOn() {
		t.Error("a trusted repo file may turn it on")
	}
	// the size cap: an untrusted file can only lower it
	if x := load(`{"index":{"body_max_file_size":5000}}`, `{"index":{"body_max_file_size":9000}}`); x.BodyMaxFileSize != 5000 {
		t.Errorf("untrusted raise over central 5000: %d", x.BodyMaxFileSize)
	}
	if x := load(`{"index":{"body_max_file_size":5000}}`, `{"index":{"body_max_file_size":100}}`); x.BodyMaxFileSize != 100 {
		t.Errorf("untrusted lowering: %d", x.BodyMaxFileSize)
	}
	if x := load(`{}`, `{"index":{"body_max_file_size":99999999}}`); x.BodyMaxFileSize != DefaultBodyMaxFileSize {
		t.Errorf("untrusted raise over the default: %d", x.BodyMaxFileSize)
	}
	if x := load(`{"index":{"body_max_file_size":5000}}`, `{"index":{"ignore":["gen"]}}`); x.BodyMaxFileSize != 5000 {
		t.Errorf("a repo file that only sets index.ignore reset the cap: %d", x.BodyMaxFileSize)
	}
	if x := load(`{"index":{"body_max_file_size":5000},"repos":{"@ROOT@":{"trust_repo_config":true}}}`, `{"index":{"body_max_file_size":9000}}`); x.BodyMaxFileSize != 9000 {
		t.Errorf("a trusted repo file may raise the cap: %d", x.BodyMaxFileSize)
	}
}
