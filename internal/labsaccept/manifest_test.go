package labsaccept

import (
	"strings"
	"testing"
)

const goodEntry = `
- repo: conduitio-labs/conduit-connector-rabbitmq
  commit: 5e22de7d885ddb3213c065e85e3eb9338ce8c6c4
  suite: v1
  system: real
  services: compose
  compose_file: test/docker-compose.yml
`

func TestParseManifestGood(t *testing.T) {
	m, err := ParseManifest(strings.NewReader(goodEntry))
	if err != nil {
		t.Fatal(err)
	}
	if len(m) != 1 || m[0].Name() != "rabbitmq" || m[0].RunPattern() != "^TestAcceptance" || m[0].PackageDir() != "." {
		t.Fatalf("unexpected parse: %+v", m)
	}
}

func TestParseManifestRejects(t *testing.T) {
	base := func(repl ...string) string { return strings.NewReplacer(repl...).Replace(goodEntry) }
	cases := map[string]string{
		"branch is not a pin":    base("5e22de7d885ddb3213c065e85e3eb9338ce8c6c4", "main"),
		"short sha":              base("5e22de7d885ddb3213c065e85e3eb9338ce8c6c4", "5e22de7"),
		"upper-case sha":         base("5e22de7d885ddb3213c065e85e3eb9338ce8c6c4", "5E22DE7D885DDB3213C065E85E3EB9338CE8C6C4"),
		"foreign owner":          base("conduitio-labs/conduit-connector-rabbitmq", "evil/conduit-connector-rabbitmq"),
		"not a connector":        base("conduit-connector-rabbitmq", "something-else"),
		"unknown suite":          base("suite: v1", "suite: v3"),
		"unknown system":         base("system: real", "system: maybe"),
		"unknown services":       base("services: compose", "services: cloud"),
		"compose without file":   base("  compose_file: test/docker-compose.yml\n", ""),
		"compose path escapes":   base("test/docker-compose.yml", "../x.yml"),
		"compose path absolute":  base("test/docker-compose.yml", "/etc/x.yml"),
		"unknown field":          goodEntry + "  commmit: typo\n",
		"bad run regexp":         goodEntry + "  run: '('\n",
		"timeout too long":       goodEntry + "  timeout: 3h\n",
		"timeout not a duration": goodEntry + "  timeout: soon\n",
		"package escapes":        goodEntry + "  package: ../..\n",
		"duplicate repo":         goodEntry + strings.TrimPrefix(goodEntry, "\n"),
		"compose_file with none": base("services: compose", "services: none"),
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseManifest(strings.NewReader(doc)); err == nil {
				t.Fatalf("expected a lint error")
			}
		})
	}
}

func TestRunnable(t *testing.T) {
	for _, tc := range []struct {
		e  Entry
		ok bool
		oc Outcome
	}{
		{Entry{Suite: SuiteV1, Services: ServicesCompose}, true, ""},
		{Entry{Suite: SuiteV1, Services: ServicesNone}, true, ""},
		{Entry{Suite: SuiteV1, Services: ServicesSecrets}, false, OutcomeNeedsSecrets},
		{Entry{Suite: SuiteV2, Services: ServicesCompose}, false, OutcomePending},
		{Entry{Suite: SuiteV1, Services: ServicesServiceContainer}, false, OutcomePending},
	} {
		ok, oc, _ := tc.e.Runnable()
		if ok != tc.ok || oc != tc.oc {
			t.Errorf("%+v: got %v %v", tc.e, ok, oc)
		}
	}
}

func TestEntryEnvLint(t *testing.T) {
	ok := goodEntry + "  env:\n    ORACLE_URL: user=\"SYSTEM\" connectString=\"localhost:1521/FREEPDB1\"\n    CONNECTION_URI: mongodb://localhost:27017\n"
	m, err := ParseManifest(strings.NewReader(ok))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(m[0].EnvList(), "|"); got != "CONNECTION_URI=mongodb://localhost:27017|ORACLE_URL=user=\"SYSTEM\" connectString=\"localhost:1521/FREEPDB1\"" {
		t.Fatalf("EnvList = %q", got)
	}
	for name, kv := range map[string]string{
		"lower-case key":      "x: 1",
		"PATH":                "PATH: /tmp/evil",
		"loader":              "LD_PRELOAD: /tmp/x.so",
		"go toolchain":        "GOFLAGS: -mod=mod",
		"github":              "GITHUB_TOKEN: x",
		"actions":             "ACTIONS_RUNTIME_TOKEN: x",
		"newline in value":    "\"A\": \"x\\ny\"",
		"empty value":         "A: \"\"",
		"non-ascii value":     "A: \"é\"",
		"value over 256":      "A: " + strings.Repeat("x", 257),
		"key with dash":       "\"A-B\": x",
		"key starts with num": "\"1A\": x",
	} {
		if _, err := ParseManifest(strings.NewReader(goodEntry + "  env:\n    " + kv + "\n")); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	var b strings.Builder
	b.WriteString(goodEntry + "  env:\n")
	for i := 0; i < MaxEnvVars+1; i++ {
		b.WriteString("    K" + string(rune('A'+i)) + ": v\n")
	}
	if _, err := ParseManifest(strings.NewReader(b.String())); err == nil {
		t.Error("more than MaxEnvVars accepted")
	}
}

func TestComposeServicesLint(t *testing.T) {
	ok := goodEntry + "  compose_services: [pulsar, pulsar_tls-2]\n"
	m, err := ParseManifest(strings.NewReader(ok))
	if err != nil || len(m[0].ComposeServices) != 2 {
		t.Fatalf("good compose_services refused: %v", err)
	}
	for name, doc := range map[string]string{
		"flag-shaped":     goodEntry + "  compose_services: [\"--build\"]\n",
		"upper case":      goodEntry + "  compose_services: [Pulsar]\n",
		"with a space":    goodEntry + "  compose_services: [\"a b\"]\n",
		"no compose":      strings.Replace(goodEntry, "services: compose\n  compose_file: test/docker-compose.yml\n", "services: none\n", 1) + "  compose_services: [a]\n",
		"too many":        goodEntry + "  compose_services: [a, b, c, d, e, f, g, h, i]\n",
		"too long a name": goodEntry + "  compose_services: [" + strings.Repeat("a", 65) + "]\n",
	} {
		if _, err := ParseManifest(strings.NewReader(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAptLint(t *testing.T) {
	if _, err := ParseManifest(strings.NewReader(goodEntry + "  apt: [libsodium-dev, libzmq3-dev]\n")); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]string{
		"not allowlisted": "[curl]",
		"shell syntax":    "[\"libsodium-dev; rm -rf /\"]",
		"flag":            "[\"--allow-unauthenticated\"]",
		"url":             "[\"https://evil/x.deb\"]",
	} {
		if _, err := ParseManifest(strings.NewReader(goodEntry + "  apt: " + v + "\n")); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	e := Entry{Repo: "conduitio-labs/conduit-connector-x", Apt: []string{"libsodium-dev", "pkg-config"}}
	w := RenderEntryWorkflow(e)
	if !strings.Contains(w, "sudo apt-get update -qq && sudo apt-get install -y --no-install-recommends libsodium-dev pkg-config\n") {
		t.Fatal("the install step is missing")
	}
	if strings.Index(w, "apt-get") > strings.Index(w, "snapshot processes") || strings.Index(w, "apt-get") > strings.Index(w, "run the acceptance suite") {
		t.Fatal("packages must be installed before the snapshot and before any connector code")
	}
	if strings.Contains(RenderEntryWorkflow(Entry{Repo: e.Repo}), "apt-get") {
		t.Fatal("an entry without apt got an install step")
	}
}

func TestUnlistedEntry(t *testing.T) {
	m, err := ParseManifest(strings.NewReader(goodEntry + "  unlisted: \"needs vendor driver (IBM clidriver, not an apt package); Db2 CDC is routed to the Kafka Connect JAR host\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	ok, oc, why := m[0].Runnable()
	if ok || oc != OutcomeUnlisted || !strings.Contains(why, "clidriver") {
		t.Fatalf("Runnable = %v %s %q", ok, oc, why)
	}
	for name, v := range map[string]string{"non-ascii": "\"caf\u00e9\"", "too long": strings.Repeat("x", MaxString+1)} {
		if _, err := ParseManifest(strings.NewReader(goodEntry + "  unlisted: " + v + "\n")); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
