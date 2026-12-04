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
