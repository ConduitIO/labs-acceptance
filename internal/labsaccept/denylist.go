package labsaccept

import (
	"regexp"
	"strings"
)

// DenyEntry is one acceptance test that can never be waived, with the reason
// and the exact place in the SDK acceptance suite that shows it.
type DenyEntry struct {
	// Name is the exact test method name in the SDK acceptance suite.
	Name string
	// Guards names the data-integrity property the test protects.
	Guards string
	// Cite is file:line locations in conduit-connector-sdk at DenylistSDKVersion.
	Cite string
}

// DenylistSDK identifies the source of IntegrityDenylist. The names were read from
// acceptance_testing.go at this tag; the runner takes the SDK version from each
// connector's pinned go.mod, so the pattern backstop below covers names this
// version does not have.
const (
	DenylistSDKRepo    = "github.com/ConduitIO/conduit-connector-sdk"
	DenylistSDKVersion = "v0.12.0"
	DenylistSDKCommit  = "ac960937b97a7b0015ab3d1b7fe5c3c1518aec80"
	DenylistSDKFile    = "acceptance_testing.go"
)

// IntegrityDenylist lists the acceptance tests that guard data integrity:
// acknowledgement correctness, positions and restart/resume, ordering and
// uniqueness of positions, no loss, and teardown of an opened connector.
//
// Selection rule, applied to every test in the v0.12.0 suite (14 tests): a test
// is listed when its body acks, reopens from a position, compares what was read
// or written against what was sent, or opens a connector and then asserts a
// clean Teardown (openSource/openDestination, lines 904-950). The nine others
// only check the specification, parameters and Configure, and stay waivable.
// Line numbers refer to DenylistSDKFile at DenylistSDKVersion.
var IntegrityDenylist = []DenyEntry{
	{
		Name:   "TestSource_Open_ResumeAtPositionSnapshot",
		Guards: "positions and resume, ack, no loss",
		Cite:   "acceptance_testing.go:615 (test), :633 (Ack of half the records), :646 (reopen at the last position), :664 (records equal, none missed)",
	},
	{
		Name:   "TestSource_Open_ResumeAtPositionCDC",
		Guards: "positions and resume, ack, no loss",
		Cite:   "acceptance_testing.go:667 (test), :691 (Ack), :704 (reopen at the last position), :712 (records equal, none missed)",
	},
	{
		Name:   "TestSource_Read_Success",
		Guards: "no loss, unique positions",
		Cite:   "acceptance_testing.go:715 (test), :743 and :758 (positions unique), :744 and :759 (records equal), :920 (Teardown must succeed)",
	},
	{
		Name:   "TestSource_Read_Timeout",
		Guards: "teardown of an opened source",
		Cite:   "acceptance_testing.go:763 (test), :767 (goroutine-leak check), :769 (openSource), :920 (Teardown must succeed)",
	},
	{
		Name:   "TestDestination_Write_Success",
		Guards: "no loss, write count equals acked count",
		Cite:   "acceptance_testing.go:849 (test), :865 (n equals records written), :868 (records read back equal), :944 (Teardown must succeed)",
	},
}

// denyPatterns is a fail-closed backstop for names an SDK version other than
// DenylistSDKVersion may use. It has no citation: it is a guess at what such a
// test guards, and it errs towards refusing a waiver. A false positive costs a
// connector a waiver it should not need; a false negative would let a data
// integrity test be waived.
var denyPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)resume|position|restart|teardown|durab|loss|order`),
	regexp.MustCompile(`(?i)(^|_)acks?(ed)?(_|$)`),
	regexp.MustCompile(`^Test(Source|Destination)_(Read|Write)_`),
}

// Denylisted reports whether a test name, or any "/"-separated element of it,
// is on the never-waivable list, and why. A waiver for a subtest of a
// denylisted test is refused too.
func Denylisted(test string) (bool, string) {
	for _, seg := range strings.Split(test, "/") {
		for _, e := range IntegrityDenylist {
			if seg == e.Name {
				return true, e.Name + " guards " + e.Guards
			}
		}
		for _, p := range denyPatterns {
			if p.MatchString(seg) {
				return true, "name matches the data-integrity pattern " + p.String()
			}
		}
	}
	return false, ""
}
