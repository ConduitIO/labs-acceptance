package labsaccept

import (
	"regexp"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

var acceptRe = regexp.MustCompile(`^TestAcceptance`)

func ev(action, test string) Event { return Event{Action: action, Package: "p", Test: test} }

func TestClassify(t *testing.T) {
	passTree := []Event{
		ev("run", "TestAcceptance"), ev("run", "TestAcceptance/TestSource_A"), ev("pass", "TestAcceptance/TestSource_A"), ev("pass", "TestAcceptance"),
	}
	with := func(extra ...Event) []Event { return append(append([]Event{}, passTree...), extra...) }
	cases := []struct {
		name string
		evs  []Event
		exit Exit
		want Outcome
	}{
		{"clean pass", passTree, Exit{}, OutcomePass},
		{"zero events is not a pass", nil, Exit{}, OutcomeNoTest},
		{"zero events and non-zero exit", nil, Exit{Code: 2}, OutcomeFail},
		{"only unrelated tests", []Event{ev("run", "TestOther"), ev("pass", "TestOther")}, Exit{}, OutcomeNoTest},
		{"timeout beats everything", passTree, Exit{TimedOut: true, Code: -1}, OutcomeTimeout},
		{"exit status non-zero with pass events", passTree, Exit{Code: 1}, OutcomeFail},
		{"subtest fails, exit 0", []Event{ev("run", "TestAcceptance"), ev("run", "TestAcceptance/X"), ev("fail", "TestAcceptance/X"), ev("pass", "TestAcceptance")}, Exit{}, OutcomeFail},
		{"skip in the tree", with(ev("run", "TestAcceptance/Y"), ev("skip", "TestAcceptance/Y")), Exit{}, OutcomeSkipped},
		{"skip outside the tree is ignored", with(ev("skip", "TestUnrelated")), Exit{}, OutcomePass},
		{"incomplete subtest (crash)", with(ev("run", "TestAcceptance/Z")), Exit{}, OutcomeFail},
		{"top-level without pass", []Event{ev("run", "TestAcceptance"), ev("run", "TestAcceptance/A"), ev("pass", "TestAcceptance/A")}, Exit{}, OutcomeFail},
		{"suite ran no cases", []Event{ev("run", "TestAcceptance"), ev("pass", "TestAcceptance")}, Exit{}, OutcomeNoTest},
		{"package fail event with exit 0", append(append([]Event{}, passTree...), Event{Action: "fail", Package: "p"}), Exit{}, OutcomeFail},
		{"second matching top-level fails", with(ev("run", "TestAcceptance_TLS"), ev("run", "TestAcceptance_TLS/A"), ev("fail", "TestAcceptance_TLS/A"), ev("fail", "TestAcceptance_TLS")), Exit{}, OutcomeFail},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.evs, tc.exit, acceptRe)
			if got.Outcome != tc.want {
				t.Fatalf("outcome %s (%s), want %s", got.Outcome, got.Reason, tc.want)
			}
		})
	}
}

func TestParseEventsRejectsGarbage(t *testing.T) {
	for _, in := range []string{"not json\n", `{"Test":"x"}` + "\n", `{"Action":"pass"}` + "\nPASS\n"} {
		if _, err := ParseEvents(strings.NewReader(in)); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
	evs, err := ParseEvents(strings.NewReader(`{"Action":"run","Test":"A"}` + "\n\n" + `{"Action":"pass","Test":"A"}` + "\n"))
	if err != nil || len(evs) != 2 {
		t.Fatalf("got %v, %v", evs, err)
	}
}

// TestClassifyProperty checks, for any interleaving of run/pass/skip/fail
// events, that pass is produced only when its stated preconditions hold, and
// that the converse holds: when they hold, the outcome is pass.
func TestClassifyProperty(t *testing.T) {
	names := []string{"TestAcceptance", "TestAcceptance/TestSource_A", "TestAcceptance/TestDestination_B", "TestAcceptance_TLS", "TestAcceptance_TLS/C", "TestOther", ""}
	actions := []string{"run", "pass", "fail", "skip", "pause", "cont", "output"}
	eventGen := rapid.Custom(func(t *rapid.T) Event {
		return Event{Action: rapid.SampledFrom(actions).Draw(t, "action"), Package: "p", Test: rapid.SampledFrom(names).Draw(t, "test")}
	})
	rapid.Check(t, func(t *rapid.T) {
		evs := rapid.SliceOfN(eventGen, 0, 40).Draw(t, "events")
		exit := Exit{Code: rapid.SampledFrom([]int{0, 0, 0, 1, 2}).Draw(t, "code"), TimedOut: rapid.SampledFrom([]bool{false, false, false, true}).Draw(t, "timeout")}
		got := Classify(evs, exit, acceptRe).Outcome

		// Independent oracle.
		final := map[string]string{}
		pkgFail := false
		for _, e := range evs {
			if e.Test == "" {
				pkgFail = pkgFail || e.Action == "fail"
				continue
			}
			switch e.Action {
			case "run", "pause", "cont":
				if _, ok := final[e.Test]; !ok {
					final[e.Test] = "incomplete"
				}
			case "pass", "fail", "skip":
				final[e.Test] = e.Action
			}
		}
		var tops []string
		for n := range final {
			if !strings.Contains(n, "/") && acceptRe.MatchString(n) {
				tops = append(tops, n)
			}
		}
		ok := exit.Code == 0 && !exit.TimedOut && !pkgFail && len(tops) > 0
		for _, top := range tops {
			subPass := 0
			for n, r := range final {
				if n == top && r != "pass" {
					ok = false
				}
				if strings.HasPrefix(n, top+"/") {
					if r != "pass" {
						ok = false
					} else {
						subPass++
					}
				}
			}
			if subPass == 0 {
				ok = false
			}
		}
		if (got == OutcomePass) != ok {
			t.Fatalf("outcome %s but oracle says pass=%v (events %v exit %+v)", got, ok, evs, exit)
		}
		if len(evs) == 0 && got == OutcomePass {
			t.Fatal("zero events produced a pass")
		}
	})
}
