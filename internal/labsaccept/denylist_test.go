package labsaccept

import (
	"regexp"
	"strings"
	"testing"
)

func TestDenylistIsCitedAndUnique(t *testing.T) {
	if len(IntegrityDenylist) == 0 {
		t.Fatal("empty denylist")
	}
	cite := regexp.MustCompile(`^` + regexp.QuoteMeta(DenylistSDKFile) + `:[0-9]+ `)
	seen := map[string]bool{}
	for _, e := range IntegrityDenylist {
		if !strings.HasPrefix(e.Name, "Test") || seen[e.Name] {
			t.Errorf("bad or duplicate entry %q", e.Name)
		}
		seen[e.Name] = true
		if e.Guards == "" || !cite.MatchString(e.Cite) {
			t.Errorf("%s needs a guarded property and a file:line citation, got %q", e.Name, e.Cite)
		}
	}
}

func TestDenylisted(t *testing.T) {
	for _, n := range []string{
		"TestAcceptance/TestSource_Open_ResumeAtPositionSnapshot",
		"TestAcceptance/TestSource_Open_ResumeAtPositionCDC",
		"TestAcceptance/TestSource_Read_Success",
		"TestAcceptance/TestSource_Read_Success/cdc", // a subtest of a denylisted test
		"TestAcceptance/TestSource_Read_Timeout",
		"TestAcceptance/TestDestination_Write_Success",
		"TestAcceptance/TestDestination_Write_Batch",    // not in v0.12.0: pattern backstop
		"TestAcceptance/TestSource_Ack_Out_Of_Order",    // not in v0.12.0: pattern backstop
		"TestAcceptance/TestSource_Teardown_Idempotent", // not in v0.12.0: pattern backstop
	} {
		if d, _ := Denylisted(n); !d {
			t.Errorf("%s is waivable", n)
		}
	}
	for _, n := range []string{
		"TestAcceptance/TestSpecifier_Exists",
		"TestAcceptance/TestSpecifier_Specify_Success",
		"TestAcceptance/TestSource_Parameters_Success",
		"TestAcceptance/TestSource_Configure_Success",
		"TestAcceptance/TestSource_Configure_RequiredParams",
		"TestAcceptance/TestDestination_Parameters_Success",
		"TestAcceptance/TestDestination_Configure_Success",
		"TestAcceptance/TestDestination_Configure_RequiredParams",
	} {
		if d, why := Denylisted(n); d {
			t.Errorf("%s is denylisted (%s) but only checks specification or configuration", n, why)
		}
	}
}

// The three tests the nats-pubsub connector skips at its pinned commit are all
// data-integrity tests, so it can have no waiver.
func TestNatsPubsubSkipsAreAllDenylisted(t *testing.T) {
	for _, n := range []string{"TestSource_Open_ResumeAtPositionSnapshot", "TestSource_Open_ResumeAtPositionCDC", "TestSource_Read_Success"} {
		if d, _ := Denylisted("TestAcceptance/" + n); !d {
			t.Errorf("%s is waivable", n)
		}
	}
}
