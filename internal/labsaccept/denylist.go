package labsaccept

import (
	"fmt"
	"strings"
)

// SDKRepo is the module whose acceptance suite the waiver lists are cited against.
const SDKRepo = "github.com/ConduitIO/conduit-connector-sdk"

// SDKSuiteFile is the file in SDKRepo that defines the acceptance tests.
const SDKSuiteFile = "acceptance_testing.go"

// DenyEntry is one acceptance test that can never be waived, with the reason
// and the exact place in the SDK acceptance suite that shows it.
type DenyEntry struct {
	// Name is the exact test method name in the SDK acceptance suite.
	Name string
	// Guards names the data-integrity property the test protects.
	Guards string
	// Cite is file:line locations in SDKSuiteFile at the suite's version.
	Cite string
}

// WaivableEntry is one acceptance test that a reviewed waiver may name.
type WaivableEntry struct {
	// Name is the exact test method name in the SDK acceptance suite.
	Name string
	// Checks says what the test covers, which is why a waiver for it is acceptable.
	Checks string
	// Cite is the SDKSuiteFile:line of the test function at the suite's version.
	Cite string
}

// SDKSuite is the cited classification of every test in the acceptance suite of
// one conduit-connector-sdk version. A version without an entry here has no
// waivable tests: every waiver for a connector built on it is refused.
//
// Selection rule: a test is denied when its body acks, reopens from a position,
// compares what was read or written against what was sent, or opens a connector
// and then asserts a clean Teardown (openSource/openDestination). The tests
// that only check the specification, parameters and Configure are waivable. The
// dispatcher method Test (line 487) is neither: it runs the others, so a waiver
// for it would waive them all.
type SDKSuite struct {
	Version  string
	Commit   string
	Waivable []WaivableEntry
	Denied   []DenyEntry
}

func waivable(file string, lines [8]int) []WaivableEntry {
	names := [8]struct{ n, c string }{
		{"TestSpecifier_Exists", "the specification is returned"},
		{"TestSpecifier_Specify_Success", "the specification is valid"},
		{"TestSource_Parameters_Success", "source parameters are declared"},
		{"TestSource_Configure_Success", "source Configure accepts valid config, then Teardown without Open"},
		{"TestSource_Configure_RequiredParams", "source Configure rejects config missing a required parameter"},
		{"TestDestination_Parameters_Success", "destination parameters are declared"},
		{"TestDestination_Configure_Success", "destination Configure accepts valid config, then Teardown without Open"},
		{"TestDestination_Configure_RequiredParams", "destination Configure rejects config missing a required parameter"},
	}
	out := make([]WaivableEntry, 0, len(names))
	for i, n := range names {
		out = append(out, WaivableEntry{Name: n.n, Checks: n.c, Cite: fmt.Sprintf("%s:%d (test function)", file, lines[i])})
	}
	return out
}

// SDKSuites is keyed by the conduit-connector-sdk version in a connector's
// go.mod. Each entry was read from SDKSuiteFile at the given commit; both
// versions have the same 14 methods (the dispatcher Test and 13 tests), split
// 5 denied and 8 waivable. v0.14.1 differs from v0.12.0 only in Configure
// plumbing (configureSource/configureDestination, specs taken from
// NewSpecification, the parameter regexp allowing "*"): no test was added and no
// data-integrity body changed. To support a new SDK version, read its file,
// add an entry with line citations, and add it to TestSDKSuitesAreCited.
var SDKSuites = map[string]SDKSuite{
	"v0.12.0": {
		Version:  "v0.12.0",
		Commit:   "ac960937b97a7b0015ab3d1b7fe5c3c1518aec80",
		Waivable: waivable(SDKSuiteFile, [8]int{506, 512, 545, 565, 580, 779, 799, 814}),
		Denied: []DenyEntry{
			{Name: "TestSource_Open_ResumeAtPositionSnapshot", Guards: "positions and resume, ack, no loss",
				Cite: "acceptance_testing.go:615 (test), :633 (Ack of half the records), :646 (reopen at the last position), :664 (records equal, none missed)"},
			{Name: "TestSource_Open_ResumeAtPositionCDC", Guards: "positions and resume, ack, no loss",
				Cite: "acceptance_testing.go:667 (test), :691 (Ack), :704 (reopen at the last position), :712 (records equal, none missed)"},
			{Name: "TestSource_Read_Success", Guards: "no loss, unique positions",
				Cite: "acceptance_testing.go:715 (test), :743 and :758 (positions unique), :744 and :759 (records equal), :920 (Teardown must succeed)"},
			{Name: "TestSource_Read_Timeout", Guards: "teardown of an opened source",
				Cite: "acceptance_testing.go:763 (test), :767 (goroutine-leak check), :769 (openSource), :920 (Teardown must succeed)"},
			{Name: "TestDestination_Write_Success", Guards: "no loss, write count equals acked count",
				Cite: "acceptance_testing.go:849 (test), :865 (n equals records written), :868 (records read back equal), :944 (Teardown must succeed)"},
		},
	},
	"v0.14.1": {
		Version:  "v0.14.1",
		Commit:   "8acb9a87bf645dfba79518b9172a12cfc063dea5",
		Waivable: waivable(SDKSuiteFile, [8]int{506, 512, 545, 564, 579, 778, 797, 812}),
		Denied: []DenyEntry{
			{Name: "TestSource_Open_ResumeAtPositionSnapshot", Guards: "positions and resume, ack, no loss",
				Cite: "acceptance_testing.go:614 (test), :632 (Ack of half the records), :645 (reopen at the last position), :663 (records equal, none missed)"},
			{Name: "TestSource_Open_ResumeAtPositionCDC", Guards: "positions and resume, ack, no loss",
				Cite: "acceptance_testing.go:666 (test), :690 (Ack), :703 (reopen at the last position), :711 (records equal, none missed)"},
			{Name: "TestSource_Read_Success", Guards: "no loss, unique positions",
				Cite: "acceptance_testing.go:714 (test), :742 and :757 (positions unique), :743 and :758 (records equal), :923 (Teardown must succeed)"},
			{Name: "TestSource_Read_Timeout", Guards: "teardown of an opened source",
				Cite: "acceptance_testing.go:762 (test), :766 (goroutine-leak check), :768 (openSource), :923 (Teardown must succeed)"},
			{Name: "TestDestination_Write_Success", Guards: "no loss, write count equals acked count",
				Cite: "acceptance_testing.go:852 (test), :868 (n equals records written), :871 (records read back equal), :947 (Teardown must succeed)"},
		},
	},
}

// CheckWaivable reports whether a waiver may name test for a connector built on
// the given SDK version, and if not, why. It is an allowlist: the test's final
// "/"-separated segment must equal, exactly and case-sensitively, one of the
// cited waivable SDK test names. Wrapper nodes (for example "TestAcceptance/cdc",
// which contains tests that ran or never ran under it), prefixes, regexp
// metacharacters and case variants are not on the list and are refused. So is a
// waiver nested under any SDK test name, and every waiver for an SDK version
// that has no cited list.
func CheckWaivable(sdkVersion, test string) (bool, string) {
	suite, ok := SDKSuites[sdkVersion]
	if !ok {
		v := sdkVersion
		if v == "" || v == "none" {
			v = "unknown"
		}
		return false, fmt.Sprintf("no cited acceptance-suite list for conduit-connector-sdk %s, so every waiver for this connector is refused", v)
	}
	segs := strings.Split(test, "/")
	last := segs[len(segs)-1]
	for _, seg := range segs[:len(segs)-1] {
		if suite.isSDKTest(seg) {
			return false, fmt.Sprintf("%s is nested under the SDK test %s; a waiver names one waivable test, not a subtest of an SDK test", test, seg)
		}
	}
	for _, w := range suite.Waivable {
		if last == w.Name {
			return true, ""
		}
	}
	for _, d := range suite.Denied {
		if last == d.Name {
			return false, d.Name + " is never waivable, it guards " + d.Guards
		}
	}
	return false, fmt.Sprintf("%q is not one of the %d waivable tests of conduit-connector-sdk %s (wrapper nodes, prefixes and unknown names are refused)", last, len(suite.Waivable), sdkVersion)
}

func (s SDKSuite) isSDKTest(name string) bool {
	for _, w := range s.Waivable {
		if w.Name == name {
			return true
		}
	}
	for _, d := range s.Denied {
		if d.Name == name {
			return true
		}
	}
	return false
}
