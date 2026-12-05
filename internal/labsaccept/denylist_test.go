package labsaccept

import (
	"regexp"
	"strings"
	"testing"
)

var waivableNames = []string{
	"TestSpecifier_Exists", "TestSpecifier_Specify_Success",
	"TestSource_Parameters_Success", "TestSource_Configure_Success", "TestSource_Configure_RequiredParams",
	"TestDestination_Parameters_Success", "TestDestination_Configure_Success", "TestDestination_Configure_RequiredParams",
}

var deniedNames = []string{
	"TestSource_Open_ResumeAtPositionSnapshot", "TestSource_Open_ResumeAtPositionCDC",
	"TestSource_Read_Success", "TestSource_Read_Timeout", "TestDestination_Write_Success",
}

func TestSDKSuitesAreCited(t *testing.T) {
	for _, v := range []string{"v0.12.0", "v0.14.1"} {
		s, ok := SDKSuites[v]
		if !ok || s.Version != v || !commitRe.MatchString(s.Commit) {
			t.Fatalf("%s: missing or malformed suite %+v", v, s)
		}
		cite := regexp.MustCompile(`^` + regexp.QuoteMeta(SDKSuiteFile) + `:[0-9]+ `)
		if len(s.Waivable) != 8 || len(s.Denied) != 5 {
			t.Errorf("%s: %d waivable, %d denied; the cited split is 8 and 5", v, len(s.Waivable), len(s.Denied))
		}
		seen := map[string]bool{}
		for _, e := range s.Denied {
			if seen[e.Name] || e.Guards == "" || !cite.MatchString(e.Cite) {
				t.Errorf("%s: bad denied entry %+v", v, e)
			}
			seen[e.Name] = true
		}
		for _, e := range s.Waivable {
			if seen[e.Name] || e.Checks == "" || !cite.MatchString(e.Cite) {
				t.Errorf("%s: bad waivable entry %+v", v, e)
			}
			seen[e.Name] = true
		}
	}
	if len(SDKSuites) != 2 {
		t.Errorf("a new SDK version needs its own citation test, have %d suites", len(SDKSuites))
	}
}

func TestCheckWaivable(t *testing.T) {
	for _, v := range []string{"v0.12.0", "v0.14.1"} {
		for _, n := range waivableNames {
			if ok, why := CheckWaivable(v, "TestAcceptance/"+n); !ok {
				t.Errorf("%s %s refused: %s", v, n, why)
			}
			// A wrapper per mode is allowed above an allowlisted test.
			if ok, why := CheckWaivable(v, "TestAcceptance/cdc/"+n); !ok {
				t.Errorf("%s cdc/%s refused: %s", v, n, why)
			}
		}
		refused := []string{
			"TestAcceptance/cdc",                       // wrapper node: 5 denied tests ran or never ran under it
			"TestAcceptance",                           // the top-level test
			"TestAcceptance/Test",                      // the dispatcher
			"TestAcceptance/TestSource_Configure",      // prefix of an allowed name
			"TestAcceptance/TestSource_Configure_Succ", // prefix
			"TestAcceptance/TestSource_Configure_Success2",
			"TestAcceptance/testsource_configure_success",    // case variant
			"TestAcceptance/TESTSOURCE_CONFIGURE_SUCCESS",    // case variant
			"TestAcceptance/TestSource_Configure_Success#01", // rerun suffix
			"TestAcceptance/TestSource_Configure_Success.*",  // regexp metacharacters
			"TestAcceptance/TestSource_.*",
			"TestAcceptance/TestSource_Configure_Success/sub", // subtest of an SDK test
			"TestAcceptance/TestSource_Read_Success/TestSource_Configure_Success",
			"TestAcceptance/TestSource_Read_Success/cdc",
			"",
		}
		for _, n := range append(refused, prefixAll("TestAcceptance/", deniedNames)...) {
			if ok, _ := CheckWaivable(v, n); ok {
				t.Errorf("%s: %q is waivable", v, n)
			}
		}
	}
}

func prefixAll(p string, ns []string) []string {
	var out []string
	for _, n := range ns {
		out = append(out, p+n)
	}
	return out
}

// An SDK version with no cited list refuses every waiver, with the reason, even
// for a name that is waivable in a cited version.
func TestCheckWaivableUnknownSDK(t *testing.T) {
	for _, v := range []string{"v0.13.0", "v0.15.0", "v0.12.0-rc1", "none", "", "V0.14.1", "v0.14.1 "} {
		for _, n := range waivableNames {
			ok, why := CheckWaivable(v, "TestAcceptance/"+n)
			if ok || !strings.Contains(why, "no cited acceptance-suite list") {
				t.Errorf("sdk %q %s: ok=%v why=%q", v, n, ok, why)
			}
		}
	}
}

// The three tests the nats-pubsub connector skips at its pinned commit are all
// data-integrity tests, so it can have no waiver.
func TestNatsPubsubSkipsAreAllDenied(t *testing.T) {
	for _, n := range []string{"TestSource_Open_ResumeAtPositionSnapshot", "TestSource_Open_ResumeAtPositionCDC", "TestSource_Read_Success"} {
		if ok, why := CheckWaivable("v0.14.1", "TestAcceptance/"+n); ok || !strings.Contains(why, "never waivable") {
			t.Errorf("%s: ok=%v why=%q", n, ok, why)
		}
	}
}
