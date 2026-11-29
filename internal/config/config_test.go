package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestValidateProfileName(t *testing.T) {
	valid := []string{"main", "work-sub_01", "airport.jp"}
	for _, name := range valid {
		if err := ValidateProfileName(name); err != nil {
			t.Errorf("expected %q to be valid, got %v", name, err)
		}
	}

	invalid := []string{"", "   ", ".", "..", "../evil", "a/b", `a\b`}
	for _, name := range invalid {
		if err := ValidateProfileName(name); err == nil {
			t.Errorf("expected %q to be invalid", name)
		}
	}
}

func TestMaskURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "(local)"},
		{"not a url", "(url)"},
		{"https://sub.example.com/api/v1/client/subscribe?token=secret123", "https://sub.example.com/…"},
	}
	for _, tc := range cases {
		if got := MaskURL(tc.in); got != tc.want {
			t.Errorf("MaskURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDeleteProfile(t *testing.T) {
	dir := t.TempDir()
	paths := Paths{
		RootDir:     dir,
		ConfigFile:  filepath.Join(dir, "config.yaml"),
		ProfilesDir: filepath.Join(dir, "profiles"),
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"alpha", "beta"} {
		if err := os.WriteFile(paths.ProfilePath(name), []byte("proxies: []\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cfg := DefaultConfig()
	cfg.ActiveProfile = "alpha"
	cfg.Profiles["alpha"] = ProfileMeta{URL: "https://a.example/sub", UpdatedAt: time.Now()}
	cfg.Profiles["beta"] = ProfileMeta{URL: "https://b.example/sub", UpdatedAt: time.Now()}

	if err := DeleteProfile(paths, cfg, "alpha"); err != nil {
		t.Fatalf("DeleteProfile failed: %v", err)
	}
	if _, exists := cfg.Profiles["alpha"]; exists {
		t.Fatalf("alpha still present in cfg.Profiles")
	}
	if _, err := os.Stat(paths.ProfilePath("alpha")); !os.IsNotExist(err) {
		t.Fatalf("expected alpha yaml file removed, stat err = %v", err)
	}
	if cfg.ActiveProfile != "beta" {
		t.Fatalf("expected ActiveProfile to switch to beta, got %q", cfg.ActiveProfile)
	}
	if err := DeleteProfile(paths, cfg, "missing"); err == nil {
		t.Fatalf("expected error deleting nonexistent profile")
	}
}

func TestBuildRuntimeConfig_FiltersInvalidCustomRuleTargets(t *testing.T) {
	dir := t.TempDir()
	paths := Paths{
		RootDir:     dir,
		ConfigFile:  filepath.Join(dir, "config.yaml"),
		ProfilesDir: filepath.Join(dir, "profiles"),
		RuntimeFile: filepath.Join(dir, "runtime.yaml"),
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatal(err)
	}

	profileYAML := `
proxies:
  - name: JP-01
    type: direct
proxy-groups:
  - name: "🤖AI网站"
    type: select
    proxies:
      - JP-01
rules:
  - MATCH,🤖AI网站
`
	if err := os.WriteFile(paths.ProfilePath("newsub"), []byte(profileYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := DefaultConfig()
	cfg.ActiveProfile = "newsub"
	cfg.CustomRules = []string{
		"DOMAIN-SUFFIX,google.com,Google", // missing in newsub -> must be skipped
		"DOMAIN-SUFFIX,openai.com,🤖AI网站",
		"DOMAIN-SUFFIX,local.dev,DIRECT,no-resolve",
	}

	if err := BuildRuntimeConfig(paths, cfg); err != nil {
		t.Fatalf("BuildRuntimeConfig failed: %v", err)
	}
	raw, err := os.ReadFile(paths.RuntimeFile)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Rules []string `yaml:"rules"`
	}
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	hasRule := func(want string) bool {
		for _, r := range parsed.Rules {
			if r == want {
				return true
			}
		}
		return false
	}
	if hasRule("DOMAIN-SUFFIX,google.com,Google") {
		t.Fatalf("expected invalid rule targeting missing group Google to be filtered out: %v", parsed.Rules)
	}
	if !hasRule("DOMAIN-SUFFIX,openai.com,🤖AI网站") {
		t.Fatalf("expected valid rule targeting 🤖AI网站 to be kept: %v", parsed.Rules)
	}
	if !hasRule("DOMAIN-SUFFIX,local.dev,DIRECT,no-resolve") {
		t.Fatalf("expected builtin DIRECT rule with no-resolve to be kept: %v", parsed.Rules)
	}
}
